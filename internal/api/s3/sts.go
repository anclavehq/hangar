package s3

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"mime"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/limiter"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/audit"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/service/sts"
)

const (
	stsNamespace         = "https://sts.amazonaws.com/doc/2011-06-15/"
	stsVersion           = "2011-06-15"
	stsMaxBodyBytes      = 32 << 10
	stsFailuresPerWindow = 10
	stsExpirationLayout  = "2006-01-02T15:04:05Z"
	stsActionAssumeRole  = "AssumeRole"
	stsActionWebIdentity = "AssumeRoleWithWebIdentity"
	stsActionCallerID    = "GetCallerIdentity"
	stsFormContentType   = "application/x-www-form-urlencoded"
	assumedRoleARNPrefix = "arn:hangar:sts:::assumed-role/"

	auditFieldMaxBytes = 256
)

// stsBodyOnlyParams never travel in a query string: URLs end up in proxy and access logs.
var stsBodyOnlyParams = []string{"WebIdentityToken", "Policy"}

type stsHandler struct {
	service *sts.Service
	now     func() time.Time
}

// registerSTS answers POST / ahead of the S3 authentication: the STS endpoint authenticates for
// itself, with a web identity token or with an sts-scoped signature. Disabled, it only says so.
func registerSTS(app *fiber.App, now func() time.Time, enabled bool) {
	if !enabled {
		app.Post("/", handleSTSDisabled)
		return
	}

	h := &stsHandler{service: sts.New(now), now: now}
	app.Post("/", noStore, newSTSLimiter(config.RateLimitMax(), false), newSTSLimiter(stsFailuresPerWindow, true), h.handle)
}

func handleSTSDisabled(c *fiber.Ctx) error {
	return writeError(c, fiber.StatusNotFound, "NotFound", "STS is not enabled on this server", c.Path())
}

// newSTSLimiter limits the requests of one client address. With failuresOnly, only the requests
// that end in an error count, which bounds token guessing without throttling honest clients.
func newSTSLimiter(max int, failuresOnly bool) fiber.Handler {
	return limiter.New(limiter.Config{
		Max:                    max,
		Expiration:             config.RateLimitWindow(),
		KeyGenerator:           clientip.Of,
		SkipSuccessfulRequests: failuresOnly,
		LimitReached: func(c *fiber.Ctx) error {
			return writeSTSError(c, fiber.StatusTooManyRequests, "Throttling", "Rate exceeded")
		},
	})
}

// noStore keeps the credentials of a response out of every cache.
func noStore(c *fiber.Ctx) error {
	c.Set(fiber.HeaderCacheControl, "no-store")
	c.Set(fiber.HeaderPragma, "no-cache")
	return c.Next()
}

func (h *stsHandler) handle(c *fiber.Ctx) error {
	params, body, err := readSTSParams(c)
	if err != nil {
		return stsFailure(c, err)
	}

	if params.Get("Version") != stsVersion {
		return stsFailure(c, stsFault{status: fiber.StatusBadRequest, code: "ValidationError", message: "Version must be " + stsVersion})
	}

	switch params.Get("Action") {
	case stsActionWebIdentity:
		return h.assumeRoleWithWebIdentity(c, params)
	case stsActionAssumeRole:
		return h.assumeRole(c, params, body)
	case stsActionCallerID:
		return h.getCallerIdentity(c, body)
	}
	return stsFailure(c, stsFault{status: fiber.StatusBadRequest, code: "InvalidAction", message: "Action is not supported"})
}

func (h *stsHandler) assumeRoleWithWebIdentity(c *fiber.Ctx, params url.Values) error {
	req, err := sessionRequest(params)
	if err != nil {
		return stsFailure(c, err)
	}

	result, err := h.service.AssumeRoleWithWebIdentity(c.Context(), sts.WebIdentityRequest{Request: req, Token: params.Get("WebIdentityToken")})
	recordSTS(c, "sts.assume_role_with_web_identity", req, anonymousActor, result, err)
	if err != nil {
		return stsFailure(c, err)
	}

	return writeSTSXML(c, webIdentityResponse{
		Xmlns: stsNamespace,
		Result: webIdentityResult{
			assumeRoleResult: newAssumeRoleResult(result),
			Subject:          result.Source.Subject,
			Audience:         result.Audience,
			Provider:         result.Issuer,
		},
		RequestID: requestIDOf(c),
	})
}

func (h *stsHandler) assumeRole(c *fiber.Ctx, params url.Values, body []byte) error {
	user, err := h.authenticateUser(c, body)
	if err != nil {
		return stsFailure(c, err)
	}

	req, err := sessionRequest(params)
	if err != nil {
		return stsFailure(c, err)
	}

	result, err := h.service.AssumeRole(sts.AssumeRoleRequest{Request: req, User: user})
	recordSTS(c, "sts.assume_role", req, user, result, err)
	if err != nil {
		return stsFailure(c, err)
	}

	return writeSTSXML(c, assumeRoleResponse{Xmlns: stsNamespace, Result: newAssumeRoleResult(result), RequestID: requestIDOf(c)})
}

// authenticateUser verifies the sts-scoped signature of an AssumeRole call and returns the user
// of the key. Legacy keys and session credentials cannot call it.
func (h *stsHandler) authenticateUser(c *fiber.Ctx, body []byte) (string, error) {
	if presentedSecurityToken(c) != "" {
		return "", stsFault{status: fiber.StatusForbidden, code: "AccessDenied", message: "session credentials cannot call AssumeRole"}
	}

	var key *auth.S3Key
	lookup := func(accessKeyID string) (string, error) {
		found, err := auth.GetS3Key(accessKeyID)
		if err != nil {
			return "", err
		}
		key = found
		return found.SecretKey, nil
	}

	if err := h.verifySignature(c, body, lookup); err != nil {
		return "", err
	}
	if key == nil || key.User == "" {
		return "", stsFault{status: fiber.StatusForbidden, code: "AccessDenied", message: "only the access keys of an IAM user can call AssumeRole"}
	}
	return key.User, nil
}

func (h *stsHandler) verifySignature(c *fiber.Ctx, body []byte, lookup SecretLookup) error {
	// A signed payload hash must be the hash of the body that is acted on, so it is always computed.
	sum := sha256.Sum256(body)
	c.Request().Header.Set(headerContentSHA256, hex.EncodeToString(sum[:]))

	if _, err := VerifySTS(adaptRequest(c), lookup, h.now()); err != nil {
		return stsSignatureFault(err)
	}
	return nil
}

func stsSignatureFault(err error) stsFault {
	switch {
	case errors.Is(err, ErrSigV4UnknownKey):
		return stsFault{status: fiber.StatusForbidden, code: "InvalidClientTokenId", message: "The security token included in the request is invalid."}
	case errors.Is(err, ErrSigV4BadSignature):
		return stsFault{status: fiber.StatusForbidden, code: "SignatureDoesNotMatch", message: "The request signature we calculated does not match the signature you provided."}
	case errors.Is(err, ErrSigV4ClockSkew):
		return stsFault{status: fiber.StatusBadRequest, code: "RequestExpired", message: "The request time is too far from the server time."}
	}
	return stsFault{status: fiber.StatusBadRequest, code: "IncompleteSignature", message: err.Error()}
}

func sessionRequest(params url.Values) (sts.Request, error) {
	req := sts.Request{
		RoleARN:     params.Get("RoleArn"),
		SessionName: params.Get("RoleSessionName"),
		Policy:      params.Get("Policy"),
	}

	if raw := params.Get("DurationSeconds"); raw != "" {
		seconds, err := strconv.Atoi(raw)
		if err != nil {
			return req, stsFault{status: fiber.StatusBadRequest, code: "ValidationError", message: "DurationSeconds must be a number of seconds"}
		}
		req.DurationSeconds = seconds
	}
	return req, nil
}

// readSTSParams merges the form body and the query string, the body first. The token and the
// session policy are accepted from the body only.
func readSTSParams(c *fiber.Ctx) (url.Values, []byte, error) {
	params := url.Values{}

	body, err := readBoundedBody(c, stsMaxBodyBytes)
	if err != nil {
		return nil, nil, stsFault{status: fiber.StatusBadRequest, code: "ValidationError", message: "The request is too large or could not be read"}
	}

	if len(body) > 0 {
		if mediaType, _, _ := mime.ParseMediaType(c.Get(fiber.HeaderContentType)); mediaType != stsFormContentType {
			return nil, nil, stsFault{status: fiber.StatusBadRequest, code: "ValidationError", message: "The body must be " + stsFormContentType}
		}
		if err := mergeForm(params, string(body)); err != nil {
			return nil, nil, err
		}
	}

	query := url.Values{}
	if err := mergeForm(query, string(c.Request().URI().QueryString())); err != nil {
		return nil, nil, err
	}
	for _, name := range stsBodyOnlyParams {
		if query.Has(name) {
			return nil, nil, stsFault{status: fiber.StatusBadRequest, code: "ValidationError", message: name + " must be sent in the request body"}
		}
	}
	for name, list := range query {
		if _, taken := params[name]; !taken {
			params[name] = list
		}
	}
	return params, body, nil
}

func mergeForm(into url.Values, encoded string) error {
	values, err := url.ParseQuery(encoded)
	if err != nil {
		return stsFault{status: fiber.StatusBadRequest, code: "ValidationError", message: "The request parameters are not valid"}
	}

	for name, list := range values {
		if _, taken := into[name]; !taken {
			into[name] = list
		}
	}
	return nil
}

// stsFault is an error with its wire form.
type stsFault struct {
	status  int
	code    string
	message string
}

func (f stsFault) Error() string { return f.code + ": " + f.message }

func stsFailure(c *fiber.Ctx, err error) error {
	var fault stsFault
	if !errors.As(err, &fault) {
		fault = faultOf(err)
	}
	return writeSTSError(c, fault.status, fault.code, fault.message)
}

// faultOf maps a service error to its wire form. The detail of failures that involve the identity
// provider or the token stays in the log: the caller is unauthenticated.
func faultOf(err error) stsFault {
	switch {
	case errors.Is(err, sts.ErrAccessDenied):
		return stsFault{status: fiber.StatusForbidden, code: "AccessDenied", message: "Access denied"}
	case errors.Is(err, sts.ErrInvalidParameter):
		return stsFault{status: fiber.StatusBadRequest, code: "InvalidParameterValue", message: err.Error()}
	case errors.Is(err, sts.ErrValidation):
		return stsFault{status: fiber.StatusBadRequest, code: "ValidationError", message: err.Error()}
	case errors.Is(err, sts.ErrMalformedPolicy):
		return stsFault{status: fiber.StatusBadRequest, code: "MalformedPolicyDocument", message: err.Error()}
	case errors.Is(err, sts.ErrLimitExceeded):
		return stsFault{status: fiber.StatusBadRequest, code: "LimitExceeded", message: "The role has reached its limit of live sessions"}
	case errors.Is(err, sts.ErrExpiredToken):
		return stsFault{status: fiber.StatusBadRequest, code: "ExpiredToken", message: "The identity token is expired"}
	case errors.Is(err, sts.ErrInvalidIdentityToken):
		return stsFault{status: fiber.StatusBadRequest, code: "InvalidIdentityToken", message: "The identity token could not be validated"}
	case errors.Is(err, sts.ErrIDPCommunication):
		log.Warn().Err(err).Msg("sts: identity provider could not be reached")
		return stsFault{status: fiber.StatusBadRequest, code: "IDPCommunicationError", message: "The identity provider could not be reached"}
	}

	log.Error().Err(err).Msg("sts: request failed")
	return stsFault{status: fiber.StatusInternalServerError, code: "InternalFailure", message: "The request processing has failed because of an unknown error"}
}

func requestIDOf(c *fiber.Ctx) string {
	reqID, _ := c.Locals("s3_req_id").(string)
	return reqID
}

type stsErrorResponse struct {
	XMLName   xml.Name `xml:"ErrorResponse"`
	Xmlns     string   `xml:"xmlns,attr"`
	Error     stsError `xml:"Error"`
	RequestID string   `xml:"RequestId"`
}

type stsError struct {
	Type    string `xml:"Type"`
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

func writeSTSError(c *fiber.Ctx, status int, code, message string) error {
	return writeXML(c, status, stsErrorResponse{
		Xmlns:     stsNamespace,
		Error:     stsError{Type: "Sender", Code: code, Message: message},
		RequestID: requestIDOf(c),
	})
}

type stsCredentials struct {
	AccessKeyID     string `xml:"AccessKeyId"`
	SecretAccessKey string `xml:"SecretAccessKey"`
	SessionToken    string `xml:"SessionToken"`
	Expiration      string `xml:"Expiration"`
}

type assumedRoleUser struct {
	AssumedRoleID string `xml:"AssumedRoleId"`
	Arn           string `xml:"Arn"`
}

type assumeRoleResult struct {
	Credentials     stsCredentials  `xml:"Credentials"`
	AssumedRoleUser assumedRoleUser `xml:"AssumedRoleUser"`
}

type assumeRoleResponse struct {
	XMLName   xml.Name         `xml:"AssumeRoleResponse"`
	Xmlns     string           `xml:"xmlns,attr"`
	Result    assumeRoleResult `xml:"AssumeRoleResult"`
	RequestID string           `xml:"ResponseMetadata>RequestId"`
}

type webIdentityResult struct {
	assumeRoleResult
	Subject  string `xml:"SubjectFromWebIdentityToken"`
	Audience string `xml:"Audience"`
	Provider string `xml:"Provider"`
}

type webIdentityResponse struct {
	XMLName   xml.Name          `xml:"AssumeRoleWithWebIdentityResponse"`
	Xmlns     string            `xml:"xmlns,attr"`
	Result    webIdentityResult `xml:"AssumeRoleWithWebIdentityResult"`
	RequestID string            `xml:"ResponseMetadata>RequestId"`
}

func newAssumeRoleResult(result *sts.Result) assumeRoleResult {
	issued := result.Credentials
	return assumeRoleResult{
		Credentials: stsCredentials{
			AccessKeyID:     issued.AccessKeyID,
			SecretAccessKey: issued.SecretKey,
			SessionToken:    issued.Token,
			Expiration:      issued.ExpiresAt.UTC().Format(stsExpirationLayout),
		},
		AssumedRoleUser: assumedRoleUser{
			AssumedRoleID: assumedRoleID(issued.AccessKeyID, result.SessionName),
			Arn:           assumedRoleARN(result.Role, result.SessionName),
		},
	}
}

func assumedRoleID(accessKeyID, sessionName string) string {
	return accessKeyID + ":" + sessionName
}

func assumedRoleARN(role, sessionName string) string {
	return assumedRoleARNPrefix + role + "/" + sessionName
}

func writeSTSXML(c *fiber.Ctx, response any) error {
	return writeXML(c, fiber.StatusOK, response)
}

// recordSTS audits an issuance or its refusal. It never holds a token, a secret or a policy.
func recordSTS(c *fiber.Ctx, action string, req sts.Request, actor string, result *sts.Result, err error) {
	if !audit.Enabled() {
		return
	}

	event := audit.Event{
		Actor:      actor,
		ActorType:  audit.ActorTypeS3Key,
		Action:     action,
		TargetType: "iam_role",
		Target:     roleLabel(req.RoleARN),
		Result:     audit.ResultSuccess,
		IP:         clientip.Of(c),
		UserAgent:  clip(string(c.Request().Header.UserAgent())),
		RequestID:  requestIDOf(c),
	}
	extra := map[string]any{"session_name": sessionNameLabel(req.SessionName)}

	if result != nil {
		event.Actor = auditActor(result)
		extra["access_key_id"] = result.Credentials.AccessKeyID
		extra["source"] = result.Source
		extra["expires_at"] = result.Credentials.ExpiresAt.UTC().Format(stsExpirationLayout)
	}
	if err != nil {
		event.Result = audit.ResultError
		event.Error = clip(err.Error())
	}

	event.Extra = extra
	audit.Record(event)
}

func auditActor(result *sts.Result) string {
	if result.Source.Provider != "" {
		return result.Source.Provider + ":" + result.Source.Subject
	}
	return result.Source.User
}

const anonymousActor = "anonymous"

// roleLabel names the role of a request for the audit trail: only a name that is valid, as the
// request is not authenticated yet. Anything else is recorded by its size.
func roleLabel(arn string) string {
	if name, err := sts.RoleNameFromARN(arn); err == nil && iam.ValidName(name) {
		return name
	}
	return fmt.Sprintf("invalid role arn (%d bytes)", len(arn))
}

func sessionNameLabel(name string) string {
	if sts.ValidSessionName(name) {
		return name
	}
	return fmt.Sprintf("invalid session name (%d bytes)", len(name))
}

func clip(value string) string {
	if len(value) <= auditFieldMaxBytes {
		return value
	}
	return strings.ToValidUTF8(value[:auditFieldMaxBytes], "") + "..."
}
