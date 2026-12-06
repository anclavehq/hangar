package s3

import (
	"encoding/xml"
	"errors"
	"fmt"
	"time"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
)

// Hangar has a single account, so every Hangar ARN leaves the account field empty and
// GetCallerIdentity answers an empty Account.
const (
	callerAccount      = ""
	userARNPrefix      = "arn:hangar:iam:::user/"
	legacyKeyARNPrefix = "arn:hangar:iam:::key/"
)

type callerIdentityResult struct {
	UserID  string `xml:"UserId"`
	Account string `xml:"Account"`
	Arn     string `xml:"Arn"`
}

type callerIdentityResponse struct {
	XMLName   xml.Name             `xml:"GetCallerIdentityResponse"`
	Xmlns     string               `xml:"xmlns,attr"`
	Result    callerIdentityResult `xml:"GetCallerIdentityResult"`
	RequestID string               `xml:"ResponseMetadata>RequestId"`
}

func (h *stsHandler) getCallerIdentity(c *fiber.Ctx, body []byte) error {
	key, err := h.authenticateCaller(c, body)
	if err != nil {
		return stsFailure(c, err)
	}

	return writeSTSXML(c, callerIdentityResponse{Xmlns: stsNamespace, Result: callerIdentityOf(key), RequestID: requestIDOf(c)})
}

// authenticateCaller verifies the sts-scoped signature of any key, with the rules of the S3
// requests: a session needs its security token, no other key may carry one, and a disabled
// user or a revoked session is refused.
func (h *stsHandler) authenticateCaller(c *fiber.Ctx, body []byte) (*auth.S3Key, error) {
	var key *auth.S3Key
	var session *iam.ActiveSession
	lookup := func(accessKeyID string) (string, error) {
		found, secret, active, err := loadCredentials(accessKeyID, true)
		if err != nil {
			return "", err
		}
		key, session = found, active
		return secret, nil
	}

	if err := h.verifySignature(c, body, lookup); err != nil {
		return nil, err
	}

	key, err := callerKey(key, session, presentedSecurityToken(c), h.now())
	if err != nil {
		return nil, err
	}

	if key.IsIdentityBound() {
		if _, err := resolveIdentity(key); err != nil {
			return nil, identityFault(key, err)
		}
	}
	return key, nil
}

func callerKey(key *auth.S3Key, session *iam.ActiveSession, token string, now time.Time) (*auth.S3Key, error) {
	if session == nil {
		if token != "" {
			return nil, stsFault{status: fiber.StatusBadRequest, code: "InvalidToken", message: "only session credentials take a security token"}
		}
		return key, nil
	}

	sessionKey, err := sessionCredentials(session, token, now)
	if errors.Is(err, errSessionExpired) {
		return nil, stsFault{status: fiber.StatusBadRequest, code: "ExpiredToken", message: err.Error()}
	}
	if err != nil {
		return nil, stsFault{status: fiber.StatusBadRequest, code: "InvalidToken", message: err.Error()}
	}
	return sessionKey, nil
}

func identityFault(key *auth.S3Key, err error) error {
	if identityRevoked(err) {
		return stsFault{status: fiber.StatusForbidden, code: "AccessDenied", message: "Access denied"}
	}
	return fmt.Errorf("resolve the identity of %s: %w", key.AccessKeyID, err)
}

// callerIdentityOf names a key the way AWS names its principals. The UserId of a session is its
// AssumedRoleId, as AWS does.
func callerIdentityOf(key *auth.S3Key) callerIdentityResult {
	switch {
	case key.Role != "":
		return callerIdentityResult{
			UserID:  assumedRoleID(key.AccessKeyID, key.SessionName),
			Account: callerAccount,
			Arn:     assumedRoleARN(key.Role, key.SessionName),
		}
	case key.User != "":
		return callerIdentityResult{UserID: key.User, Account: callerAccount, Arn: userARNPrefix + key.User}
	}
	return callerIdentityResult{UserID: key.AccessKeyID, Account: callerAccount, Arn: legacyKeyARNPrefix + key.AccessKeyID}
}
