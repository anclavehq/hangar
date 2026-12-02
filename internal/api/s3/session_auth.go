package s3

import (
	"errors"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
)

const (
	headerSecurityToken = "X-Amz-Security-Token"
	clockLocal          = "s3_clock"
)

var (
	errSessionExpired      = errors.New("the security token included in the request is expired")
	errSessionTokenInvalid = errors.New("the security token included in the request is invalid")
)

// presentedSecurityToken returns the token of the request: the header of a header-signed request,
// the query parameter of a presigned URL.
func presentedSecurityToken(c *fiber.Ctx) string {
	if len(c.Request().Header.Peek(fiber.HeaderAuthorization)) > 0 {
		return string(c.Request().Header.Peek(headerSecurityToken))
	}
	return queryFirst(string(c.Request().URI().QueryString()), headerSecurityToken)
}

// sessionCredentials turns a session whose signature checked out into the key the rest of the
// pipeline sees. A key of this kind has no permissions of its own: policies decide.
func sessionCredentials(session *iam.ActiveSession, token string, now time.Time) (*auth.S3Key, error) {
	if session.Expired(now) {
		dropSession(session.AccessKeyID)
		return nil, errSessionExpired
	}
	if token == "" || !session.CheckToken(token) {
		return nil, errSessionTokenInvalid
	}

	return sessionKeyOf(session), nil
}

func sessionKeyOf(session *iam.ActiveSession) *auth.S3Key {
	return &auth.S3Key{
		AccessKeyID: session.AccessKeyID,
		Permissions: []string{},
		Buckets:     []string{},
		CreatedAt:   session.CreatedAt,
		Role:        session.Role,
		SessionName: session.SessionName,
	}
}

func dropSession(accessKeyID string) {
	if err := iam.DeleteSession(accessKeyID); err != nil {
		log.Warn().Err(err).Str("access_key_id", accessKeyID).Msg("sts: failed to delete an expired session")
	}
}

func sessionCredentialsError(c *fiber.Ctx, err error) error {
	if errors.Is(err, errSessionExpired) {
		return writeError(c, fiber.StatusBadRequest, "ExpiredToken", err.Error(), c.Path())
	}
	return writeError(c, fiber.StatusBadRequest, "InvalidToken", err.Error(), c.Path())
}

// requestClock returns the clock of the router for handlers that do not receive it.
func requestClock(c *fiber.Ctx) time.Time {
	if now, ok := c.Locals(clockLocal).(func() time.Time); ok {
		return now()
	}
	return time.Now()
}
