package iam

import (
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/policy"
	"github.com/anclavehq/hangar/internal/testutil"
)

const (
	readAlpha  = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::alpha/*"]}]}`
	writeAlpha = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:PutObject"],"Resource":["arn:aws:s3:::alpha/*"]}]}`
	denySecret = `{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Action":["s3:*"],"Resource":["arn:aws:s3:::alpha/secret/*"]}]}`
	allowAll   = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}`
)

func setup(t *testing.T) {
	t.Helper()
	testutil.SetupDB(t)
}

func mustPolicy(t *testing.T, name, document string) {
	t.Helper()
	if _, err := CreatePolicy(name, []byte(document)); err != nil {
		t.Fatalf("create policy %s: %v", name, err)
	}
}

func mustUser(t *testing.T, name string, policies ...string) {
	t.Helper()
	if _, err := CreateUser(name); err != nil {
		t.Fatalf("create user %s: %v", name, err)
	}
	for _, p := range policies {
		if _, err := AttachUserPolicy(name, p); err != nil {
			t.Fatalf("attach %s to %s: %v", p, name, err)
		}
	}
}

func decide(t *testing.T, user, action, resource string) policy.Decision {
	t.Helper()

	identity, err := Resolve(user)
	if err != nil {
		t.Fatalf("resolve %s: %v", user, err)
	}
	return identity.Evaluate(policy.Request{Principal: "KEY", Action: action, Resource: resource})
}

func TestIdentityDecisionMatrix(t *testing.T) {
	setup(t)
	mustPolicy(t, "read", readAlpha)
	mustPolicy(t, "write", writeAlpha)
	mustPolicy(t, "deny-secret", denySecret)
	mustPolicy(t, "all", allowAll)

	mustUser(t, "reader", "read")
	mustUser(t, "readwriter", "read", "write")
	mustUser(t, "guarded", "all", "deny-secret")
	mustUser(t, "empty")

	if _, err := CreateGroup("writers"); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := AttachGroupPolicy("writers", "write"); err != nil {
		t.Fatalf("attach group policy: %v", err)
	}
	mustUser(t, "grouped", "read")
	if _, err := AddGroupMember("writers", "grouped"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	mustUser(t, "denied-by-group", "all")
	if _, err := CreateGroup("guards"); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := AttachGroupPolicy("guards", "deny-secret"); err != nil {
		t.Fatalf("attach group policy: %v", err)
	}
	if _, err := AddGroupMember("guards", "denied-by-group"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	tests := []struct {
		name     string
		user     string
		action   string
		resource string
		want     policy.Decision
	}{
		{"allow from a user policy", "reader", "s3:GetObject", "arn:aws:s3:::alpha/doc", policy.Allowed},
		{"other action is not applicable", "reader", "s3:PutObject", "arn:aws:s3:::alpha/doc", policy.NotApplicable},
		{"other bucket is not applicable", "reader", "s3:GetObject", "arn:aws:s3:::beta/doc", policy.NotApplicable},
		{"unknown action is not applicable", "readwriter", "s3:NoSuchAction", "arn:aws:s3:::alpha/doc", policy.NotApplicable},
		{"allows across two policies", "readwriter", "s3:PutObject", "arn:aws:s3:::alpha/doc", policy.Allowed},
		{"deny beats allow", "guarded", "s3:GetObject", "arn:aws:s3:::alpha/secret/doc", policy.Denied},
		{"allow outside the deny", "guarded", "s3:GetObject", "arn:aws:s3:::alpha/open/doc", policy.Allowed},
		{"user without policy", "empty", "s3:GetObject", "arn:aws:s3:::alpha/doc", policy.NotApplicable},
		{"group policy is inherited", "grouped", "s3:PutObject", "arn:aws:s3:::alpha/doc", policy.Allowed},
		{"user policy still applies in a group", "grouped", "s3:GetObject", "arn:aws:s3:::alpha/doc", policy.Allowed},
		{"deny from a group beats a user allow", "denied-by-group", "s3:GetObject", "arn:aws:s3:::alpha/secret/doc", policy.Denied},
		{"star resource matches a bucketless action", "guarded", "s3:ListAllMyBuckets", "arn:aws:s3:::*", policy.Allowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := decide(t, tt.user, tt.action, tt.resource); got != tt.want {
				t.Errorf("decision = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestResolveRefusesMissingAndDisabledUsers(t *testing.T) {
	setup(t)
	mustUser(t, "someone")

	if _, err := Resolve("nobody"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown user: %v, want ErrUserNotFound", err)
	}

	if _, err := SetUserDisabled("someone", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := Resolve("someone"); !errors.Is(err, ErrUserDisabled) {
		t.Errorf("disabled user: %v, want ErrUserDisabled", err)
	}

	if _, err := SetUserDisabled("someone", false); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, err := Resolve("someone"); err != nil {
		t.Errorf("re-enabled user: %v", err)
	}

	if err := DeleteUser("someone"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := Resolve("someone"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("deleted user: %v, want ErrUserNotFound", err)
	}
}

func TestResolveFailsClosedOnBrokenStoredData(t *testing.T) {
	setup(t)
	mustPolicy(t, "read", readAlpha)
	mustPolicy(t, "deny-secret", denySecret)
	mustUser(t, "someone", "read", "deny-secret")

	if _, err := Resolve("someone"); err != nil {
		t.Fatalf("resolve before corruption: %v", err)
	}

	db := database.LocalStore()
	if err := db.Put(policyKey("deny-secret"), []byte(`{"name":"deny-secret","document":{"Version":"2012-10-17","Statement":"bad"}}`)); err != nil {
		t.Fatalf("corrupt: %v", err)
	}
	if _, err := Resolve("someone"); !errors.Is(err, policy.ErrMalformedPolicy) {
		t.Errorf("malformed policy: %v, want ErrMalformedPolicy", err)
	}

	if err := db.Delete(policyKey("deny-secret")); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := Resolve("someone"); !errors.Is(err, ErrPolicyNotFound) {
		t.Errorf("missing policy: %v, want ErrPolicyNotFound", err)
	}

	if err := db.Put(userKey("someone"), []byte(`{`)); err != nil {
		t.Fatalf("corrupt user: %v", err)
	}
	if _, err := Resolve("someone"); err == nil || errors.Is(err, ErrUserNotFound) {
		t.Errorf("corrupt user record: %v, want a decode error", err)
	}
}

func TestResolveSeesChangesAtOnce(t *testing.T) {
	setup(t)
	mustPolicy(t, "read", readAlpha)
	mustUser(t, "someone")

	if got := decide(t, "someone", "s3:GetObject", "arn:aws:s3:::alpha/doc"); got != policy.NotApplicable {
		t.Fatalf("before attach: %v", got)
	}
	if _, err := AttachUserPolicy("someone", "read"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if got := decide(t, "someone", "s3:GetObject", "arn:aws:s3:::alpha/doc"); got != policy.Allowed {
		t.Fatalf("after attach: %v", got)
	}
	if _, err := DetachUserPolicy("someone", "read"); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if got := decide(t, "someone", "s3:GetObject", "arn:aws:s3:::alpha/doc"); got != policy.NotApplicable {
		t.Fatalf("after detach: %v", got)
	}
}
