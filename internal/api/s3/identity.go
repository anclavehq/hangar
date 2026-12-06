package s3

import (
	"errors"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/service/policy"
)

const identityLocal = "s3_identity"

const listAllMyBucketsAction = "s3:ListAllMyBuckets"

// identityMiddleware authorizes the requests of user keys and session keys. It runs after the
// bucket policy middleware and answers "no" unless an identity policy or the bucket policy allows
// the request, so no handler is reached by such a key without a policy Allow. An identity Allow is
// recorded as a policy decision, which is what the handlers already accept in place of a key
// permission. Legacy keys pass through untouched.
func identityMiddleware(c *fiber.Ctx) error {
	k, ok := c.Locals("s3_key").(*auth.S3Key)
	if !ok || k == nil || !k.IsIdentityBound() {
		return c.Next()
	}

	identity, err := resolveIdentity(k)
	if err != nil {
		return identityError(c, err)
	}
	c.Locals(identityLocal, identity)

	if authorizedPerObject(c) {
		return c.Next()
	}

	action, resource, known := requestTarget(c)
	if !known {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access Denied", c.Path())
	}

	switch identity.Evaluate(policy.Request{
		Principal: k.AccessKeyID,
		Action:    action,
		Resource:  resource,
		Context:   conditionContext(c, false),
	}) {
	case policy.Denied:
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access Denied", c.Path())
	case policy.Allowed:
		c.Locals(policyDecisionLocal, policy.Allowed)
		return c.Next()
	}

	if policyAllows(c) {
		return c.Next()
	}
	return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access Denied", c.Path())
}

// requestTarget names the action and the resource of the request; a request outside the known
// shapes is not known and must be denied.
func requestTarget(c *fiber.Ctx) (action, resource string, known bool) {
	name := bucketFromPath(c.Path())
	if name != "" {
		return s3Action(c, objectKey(c) != ""), s3Resource(name, objectKey(c)), true
	}

	if c.Method() == fiber.MethodGet || c.Method() == fiber.MethodHead {
		return listAllMyBucketsAction, policy.BucketResource("*"), true
	}
	return "", "", false
}

func resolveIdentity(k *auth.S3Key) (*iam.Identity, error) {
	if k.Role != "" {
		return iam.ResolveSession(k.AccessKeyID)
	}
	return iam.Resolve(k.User)
}

func identityError(c *fiber.Ctx, err error) error {
	if identityRevoked(err) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access Denied", c.Path())
	}
	return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), c.Path())
}

func identityRevoked(err error) bool {
	return errors.Is(err, iam.ErrUserNotFound) || errors.Is(err, iam.ErrUserDisabled) ||
		errors.Is(err, iam.ErrRoleNotFound) || errors.Is(err, iam.ErrSessionNotFound) || errors.Is(err, iam.ErrSessionInvalid)
}

func currentIdentity(c *fiber.Ctx) *iam.Identity {
	identity, _ := c.Locals(identityLocal).(*iam.Identity)
	return identity
}

// auditIdentity names who acted for the audit trail: the user of a user key, the role and session
// name of a session key.
func auditIdentity(c *fiber.Ctx) map[string]string {
	k, ok := c.Locals("s3_key").(*auth.S3Key)
	if !ok || k == nil {
		return nil
	}

	switch {
	case k.Role != "":
		return map[string]string{"role": k.Role, "session": k.SessionName}
	case k.User != "":
		return map[string]string{"user": k.User}
	}
	return nil
}
