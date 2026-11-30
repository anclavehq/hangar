package s3

import (
	"errors"
	"fmt"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/policy"
)

type objectAccess struct {
	info       *bucket.BucketInfo
	doc        *policy.Document
	principal  string
	anonymous  bool
	context    map[string][]string
	keyAllowed bool
}

func newObjectAccess(c *fiber.Ctx, info *bucket.BucketInfo, principal string, keyAllowed bool) (objectAccess, error) {
	access := objectAccess{
		info:       info,
		principal:  principal,
		anonymous:  isAnonymous(c),
		keyAllowed: keyAllowed,
	}
	if !info.HasPolicy {
		return access, nil
	}

	_, doc, err := bucket.GetPolicy(info.Name)
	if errors.Is(err, bucket.ErrNoBucketPolicy) {
		return access, nil
	}
	if err != nil {
		return access, fmt.Errorf("load policy of bucket %s: %w", info.Name, err)
	}

	access.doc = doc
	access.context = conditionContext(c, access.anonymous)
	return access, nil
}

func (a objectAccess) hasPolicy() bool {
	return a.doc != nil
}

func (a objectAccess) allows(action, key string) bool {
	if a.doc == nil {
		return a.keyAllowed
	}

	decision := a.doc.Evaluate(policy.Request{
		Principal: a.principal,
		Action:    action,
		Resource:  policy.ObjectResource(a.info.Name, key),
		Context:   a.context,
	})
	if decision == policy.Allowed && a.anonymous && a.info.RestrictsPublicPolicy() && a.doc.IsPublic() {
		decision = policy.NotApplicable
	}

	switch decision {
	case policy.Denied:
		return false
	case policy.Allowed:
		return true
	}
	return a.keyAllowed
}

func authorizedPerObject(c *fiber.Ctx) bool {
	if c.Method() != fiber.MethodPost || objectKey(c) != "" {
		return false
	}
	return c.Request().URI().QueryArgs().Has("delete") || isPostPolicyUpload(c)
}

func versionedAction(action, versionAction, versionID string) string {
	if versionID != "" {
		return versionAction
	}
	return action
}

func copySourceAllowed(c *fiber.Ctx, srcBucket, srcKey, srcVersion string) (bool, error) {
	keyAllowed := keyHasPerm(c, auth.PermRead) && keyScopeAllows(c, srcBucket)

	info, err := bucket.GetBucket(srcBucket)
	if err != nil {
		return keyAllowed, nil
	}
	if isAnonymous(c) {
		keyAllowed = info.PubliclyReadable()
	}

	access, err := newObjectAccess(c, info, currentKey(c), keyAllowed)
	if err != nil {
		return false, fmt.Errorf("authorize copy source %s/%s: %w", srcBucket, srcKey, err)
	}
	return access.allows(versionedAction("s3:GetObject", "s3:GetObjectVersion", srcVersion), srcKey), nil
}
