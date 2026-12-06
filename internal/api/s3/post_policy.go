package s3

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"mime/multipart"
	"net/url"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/gofiber/fiber/v2"
)

const (
	filenamePlaceholder = "${filename}"
	postDateLayout      = "20060102T150405Z"
)

type postPolicyDoc struct {
	Expiration string            `json:"expiration"`
	Conditions []json.RawMessage `json:"conditions"`
}

func handlePostPolicy(c *fiber.Ctx) error {
	bucketName := c.Params("bucket")

	form, err := c.MultipartForm()
	if err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedPOSTRequest", err.Error(), "/"+bucketName)
	}

	formLower := make(map[string][]string, len(form.Value))
	for k, v := range form.Value {
		formLower[strings.ToLower(k)] = v
	}

	get := func(k string) string {
		if v := formLower[strings.ToLower(k)]; len(v) > 0 {
			return v[0]
		}
		return ""
	}

	policyB64 := get("policy")
	signature := get("x-amz-signature")
	credential := get("x-amz-credential")
	amzDate := get("x-amz-date")
	algorithm := get("x-amz-algorithm")
	keyTpl := get("key")

	if policyB64 == "" || signature == "" || credential == "" || amzDate == "" || keyTpl == "" {
		return writeError(c, fiber.StatusBadRequest, "MalformedPOSTRequest", "missing required form fields", "/"+bucketName)
	}
	if algorithm != "AWS4-HMAC-SHA256" {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "unsupported algorithm", "/"+bucketName)
	}

	credParts := strings.Split(credential, "/")
	if len(credParts) < 5 {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "malformed credential", "/"+bucketName)
	}
	accessKey, date, region, service := credParts[0], credParts[1], credParts[2], credParts[3]
	if service != "s3" {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", "credential service must be s3", "/"+bucketName)
	}

	if err := checkPostDate(amzDate, date); err != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+bucketName)
	}

	k, secret, session, kErr := loadCredentials(accessKey, config.STSEnabled())
	if kErr != nil {
		return writeError(c, fiber.StatusForbidden, "InvalidAccessKeyId", "unknown access key", "/"+bucketName)
	}

	signingKey := DeriveSigningKey(secret, date, region, service)
	expected := hex.EncodeToString(hmacSHA256(signingKey, []byte(policyB64)))
	if !hmac.Equal([]byte(expected), []byte(signature)) {
		return writeError(c, fiber.StatusForbidden, "SignatureDoesNotMatch", "signature mismatch", "/"+bucketName)
	}

	if tokenErr := checkPostPolicyToken(c, session, get("x-amz-security-token")); tokenErr != nil {
		return sessionCredentialsError(c, tokenErr)
	}

	rawPolicy, decErr := base64.StdEncoding.DecodeString(policyB64)
	if decErr != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedPolicy", decErr.Error(), "/"+bucketName)
	}

	var doc postPolicyDoc
	if err := json.Unmarshal(rawPolicy, &doc); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedPolicy", err.Error(), "/"+bucketName)
	}

	if doc.Expiration == "" {
		return writeError(c, fiber.StatusBadRequest, "MalformedPolicy", "policy expiration required", "/"+bucketName)
	}
	exp, expErr := time.Parse(time.RFC3339, doc.Expiration)
	if expErr != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedPolicy", "invalid expiration", "/"+bucketName)
	}
	if time.Now().After(exp) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "policy expired", "/"+bucketName)
	}

	fileHdr, fileErr := pickFormFile(form)
	if fileErr != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedPOSTRequest", fileErr.Error(), "/"+bucketName)
	}

	objectKey := strings.ReplaceAll(keyTpl, filenamePlaceholder, fileHdr.Filename)
	if len(objectKey) > maxObjectKeyBytes {
		return writeKeyTooLong(c, bucketName, objectKey)
	}

	if err := validatePolicyConditions(doc.Conditions, bucketName, objectKey, fileHdr.Size, formLower); err != nil {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), "/"+bucketName+"/"+objectKey)
	}

	redirectField, redirectTarget := postRedirectField(get)
	if redirectField != "" && !policyCoversField(doc.Conditions, redirectField) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Invalid according to Policy: Extra input fields: "+redirectField, "/"+bucketName+"/"+objectKey)
	}

	if k.IsIdentityBound() {
		identity, err := resolveIdentity(k)
		if err != nil {
			return identityError(c, err)
		}
		c.Locals(identityLocal, identity)
	}

	keyAllowed := (k.HasPermission(auth.PermAdmin) || k.HasPermission(auth.PermWrite)) && k.AllowsBucket(bucketName)

	info, err := bucket.GetBucket(bucketName)
	if err != nil {
		if !keyAllowed {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+bucketName)
		}
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+bucketName)
	}

	access, err := newObjectAccess(c, info, k.AccessKeyID, keyAllowed)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+bucketName)
	}
	if access.hasPolicy() {
		access.context = postConditionContext(c, get)
	}
	if !access.allows("s3:PutObject", objectKey) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+bucketName+"/"+objectKey)
	}

	fields, fieldsResp := parsePostObjectFields(c, get, bucketName, objectKey)
	if fieldsResp != nil {
		return fieldsResp()
	}

	src, openErr := fileHdr.Open()
	if openErr != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", openErr.Error(), "/"+bucketName)
	}
	defer src.Close()

	contentType := get("Content-Type")
	if contentType == "" {
		contentType = fileHdr.Header.Get("Content-Type")
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	headers, headersErr := objectHeadersFromForm(form.Value)
	if headersErr != nil {
		return objectHeadersErrorResponse(c, headersErr, "/"+bucketName+"/"+objectKey)
	}

	putReq := &object.PutObjectRequest{
		Bucket:              bucketName,
		Key:                 objectKey,
		Body:                src,
		ContentLength:       fileHdr.Size,
		ContentType:         contentType,
		SSE:                 fields.sse,
		Tags:                fields.tags,
		ObjectLockLegalHold: fields.legalHold,
		Headers:             headers,
		DeferObjectHash:     true,
		Ctx:                 c.UserContext(),
		Event:               events.ObjectCreatedPost,
		Origin:              requestOrigin{c: c},
	}
	if fields.retention != nil {
		putReq.ObjectLockMode = fields.retention.Mode
		putReq.ObjectLockRetainUntilMilli = fields.retention.RetainUntilMilli
	}

	res, putErr := object.PutObject(putReq)
	if putErr != nil {
		if ok, r := sseErrorResponse(c, putErr, "/"+bucketName+"/"+objectKey); ok {
			return r
		}
		if errors.Is(putErr, object.ErrObjectLockHeld) {
			return writeError(c, fiber.StatusForbidden, "AccessDenied", putErr.Error(), "/"+bucketName+"/"+objectKey)
		}
		if errors.Is(putErr, object.ErrQuotaExceeded) {
			return writeError(c, fiber.StatusRequestEntityTooLarge, "EntityTooLarge", "Quota exceeded", "/"+bucketName+"/"+objectKey)
		}
		if drivesUnavailable(putErr) {
			return writeError(c, fiber.StatusServiceUnavailable, "ServiceUnavailable", "Not enough drives are online to store the object.", "/"+bucketName+"/"+objectKey)
		}
		if ok, r := sseErrorResponse(c, putErr, "/"+bucketName+"/"+objectKey); ok {
			return r
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", putErr.Error(), "/"+bucketName+"/"+objectKey)
	}

	c.Set("ETag", res.ETag)
	if res.VersionID != "" {
		c.Set("x-amz-version-id", res.VersionID)
	}
	echoSSEResponse(c, res.SSEResult)

	if location, ok := postRedirectLocation(redirectTarget, bucketName, objectKey, res.ETag); ok {
		c.Set("Location", location)
		return c.SendStatus(fiber.StatusSeeOther)
	}
	c.Set("Location", "/"+bucketName+"/"+objectKey)

	if status := get("success_action_status"); status == "201" {
		return c.SendStatus(fiber.StatusCreated)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

type postObjectFields struct {
	sse       *object.SSERequest
	tags      []storage.Tag
	retention *object.RetentionInput
	legalHold bool
}

func parsePostObjectFields(c *fiber.Ctx, get fieldLookup, bucketName, objectKey string) (postObjectFields, errorResponse) {
	resource := "/" + bucketName + "/" + objectKey

	sseReq, err := parseSSEFields(get)
	if err != nil {
		return postObjectFields{}, func() error {
			if ok, r := sseErrorResponse(c, err, resource); ok {
				return r
			}
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), resource)
		}
	}

	tags, tagsResp := parsePostTagging(c, get("tagging"), resource)
	if tagsResp != nil {
		return postObjectFields{}, tagsResp
	}

	retention, legalHold, err := parseObjectLockFields(get)
	if err != nil {
		return postObjectFields{}, func() error {
			return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), resource)
		}
	}

	if lockResp := requireObjectLockBucket(c, bucketName, objectKey, retention, legalHold); lockResp != nil {
		return postObjectFields{}, lockResp
	}

	return postObjectFields{
		sse:       sseReq,
		tags:      tags,
		retention: retention,
		legalHold: legalHold,
	}, nil
}

func parsePostTagging(c *fiber.Ctx, document, resource string) ([]storage.Tag, errorResponse) {
	if document == "" {
		return nil, nil
	}

	var in TaggingXML
	if err := xml.Unmarshal([]byte(document), &in); err != nil {
		return nil, func() error { return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), resource) }
	}

	tags := storageTagsFromXML(&in)
	if err := bucket.ValidateTags(tags); err != nil {
		return nil, func() error { return writeError(c, fiber.StatusBadRequest, "InvalidTag", err.Error(), resource) }
	}
	return tags, nil
}

func checkPostDate(amzDate, scopeDate string) error {
	requestTime, err := time.Parse(postDateLayout, amzDate)
	if err != nil {
		return fmt.Errorf("invalid x-amz-date %q: must be ISO8601 basic format", amzDate)
	}

	if err := checkScopeDate(scopeDate, requestTime); err != nil {
		return fmt.Errorf("invalid credential date, date is not the same as x-amz-date: %w", err)
	}
	return nil
}

func postRedirectField(get fieldLookup) (string, string) {
	if target := get("success_action_redirect"); target != "" {
		return "success_action_redirect", target
	}
	if target := get("redirect"); target != "" {
		return "redirect", target
	}
	return "", ""
}

func postRedirectLocation(target, bucketName, objectKey, etag string) (string, bool) {
	if target == "" {
		return "", false
	}

	u, err := url.Parse(target)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}

	query := u.Query()
	query.Set("bucket", bucketName)
	query.Set("key", objectKey)
	query.Set("etag", etag)
	u.RawQuery = query.Encode()
	return u.String(), true
}

func policyCoversField(conditions []json.RawMessage, field string) bool {
	for _, raw := range conditions {
		var arr []interface{}
		if err := json.Unmarshal(raw, &arr); err == nil {
			if len(arr) == 3 {
				name, _ := arr[1].(string)
				if strings.EqualFold(strings.TrimPrefix(name, "$"), field) {
					return true
				}
			}
			continue
		}

		var obj map[string]interface{}
		if err := json.Unmarshal(raw, &obj); err != nil {
			continue
		}
		for name := range obj {
			if strings.EqualFold(name, field) {
				return true
			}
		}
	}
	return false
}

func pickFormFile(form *multipart.Form) (*multipart.FileHeader, error) {
	if files, ok := form.File["file"]; ok && len(files) > 0 {
		return files[0], nil
	}
	for _, headers := range form.File {
		if len(headers) > 0 {
			return headers[0], nil
		}
	}
	return nil, fmt.Errorf("no file field in form")
}

func validatePolicyConditions(conditions []json.RawMessage, bucketName, objectKey string, size int64, formValues map[string][]string) error {
	for _, raw := range conditions {
		raw = []byte(strings.TrimSpace(string(raw)))
		if len(raw) == 0 {
			continue
		}
		if raw[0] == '[' {
			var arr []interface{}
			if err := json.Unmarshal(raw, &arr); err != nil {
				return fmt.Errorf("malformed condition: %w", err)
			}
			if len(arr) < 2 {
				return fmt.Errorf("malformed condition")
			}
			op, _ := arr[0].(string)
			switch op {
			case "content-length-range":
				if len(arr) != 3 {
					return fmt.Errorf("malformed content-length-range")
				}
				minV, _ := toInt64(arr[1])
				maxV, _ := toInt64(arr[2])
				if size < minV || size > maxV {
					return fmt.Errorf("content-length out of range")
				}
			case "eq", "starts-with":
				if len(arr) != 3 {
					return fmt.Errorf("malformed %s condition", op)
				}
				field, _ := arr[1].(string)
				val, _ := arr[2].(string)
				field = strings.TrimPrefix(strings.ToLower(field), "$")
				actual := lookupFormValue(formValues, field, bucketName, objectKey)
				if op == "eq" && !policyValueEquals(formValues, field, actual, val) {
					return fmt.Errorf("condition %s mismatch on %s", op, field)
				}
				if op == "starts-with" && !strings.HasPrefix(actual, val) {
					return fmt.Errorf("condition starts-with mismatch on %s", field)
				}
			default:
				return fmt.Errorf("unsupported condition operator %q", op)
			}
		} else if raw[0] == '{' {
			var obj map[string]string
			if err := json.Unmarshal(raw, &obj); err != nil {
				return fmt.Errorf("malformed condition: %w", err)
			}
			for field, val := range obj {
				field = strings.ToLower(field)
				actual := lookupFormValue(formValues, field, bucketName, objectKey)
				if !policyValueEquals(formValues, field, actual, val) {
					return fmt.Errorf("condition mismatch on %s", field)
				}
			}
		} else {
			return fmt.Errorf("malformed condition")
		}
	}
	return nil
}

func policyValueEquals(form map[string][]string, field, actual, want string) bool {
	if actual == want {
		return true
	}

	if field != "key" {
		return false
	}

	templates := form["key"]
	if len(templates) == 0 {
		return false
	}

	return strings.Contains(templates[0], filenamePlaceholder) && templates[0] == want
}

func lookupFormValue(form map[string][]string, field, bucketName, objectKey string) string {
	switch field {
	case "bucket":
		return bucketName
	case "key":
		return objectKey
	}
	if v, ok := form[field]; ok && len(v) > 0 {
		return v[0]
	}
	return ""
}

func toInt64(v interface{}) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int:
		return int64(t), true
	case int64:
		return t, true
	}
	return 0, false
}

// loadCredentials loads the key that signed a request and its secret. A session key exists only
// while STS is enabled, and its session is returned with it. A stored key always works: an id
// that has the session prefix but no session is looked up as an ordinary key.
func loadCredentials(accessKey string, sessionsEnabled bool) (*auth.S3Key, string, *iam.ActiveSession, error) {
	if sessionsEnabled && strings.HasPrefix(accessKey, auth.SessionKeyPrefix) {
		session, err := iam.LookupSession(accessKey)
		if err == nil {
			return sessionKeyOf(session), session.Secret(), session, nil
		}
		if !errors.Is(err, iam.ErrSessionNotFound) {
			return nil, "", nil, err
		}
	}

	k, err := auth.GetS3Key(accessKey)
	if err != nil {
		return nil, "", nil, err
	}
	return k, k.SecretKey, nil, nil
}

// checkPostPolicyToken applies to a form the rule of the other requests: a session key needs its
// security token, once the signature is known good, and no other key may carry one.
func checkPostPolicyToken(c *fiber.Ctx, session *iam.ActiveSession, token string) error {
	if session == nil {
		if token != "" {
			return errSessionTokenInvalid
		}
		return nil
	}

	_, err := sessionCredentials(session, token, requestClock(c))
	return err
}
