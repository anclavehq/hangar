package iam

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/policy"
)

func TestRoleLifecycle(t *testing.T) {
	setup(t)
	mustPolicy(t, "read", readAlpha)

	created, err := CreateRole("analysts", 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.MaxSessionSeconds != DefaultSessionSeconds || len(created.Trust) != 0 || created.Policies == nil {
		t.Errorf("created role = %+v", created)
	}

	if _, err := CreateRole("analysts", 0); !errors.Is(err, ErrRoleExists) {
		t.Errorf("duplicate: %v, want ErrRoleExists", err)
	}
	if _, err := CreateRole("bad name", 0); !errors.Is(err, ErrInvalidName) {
		t.Errorf("invalid name: %v, want ErrInvalidName", err)
	}
	for _, seconds := range []int{899, 43201, -1} {
		if _, err := CreateRole("short", seconds); !errors.Is(err, ErrInvalidDuration) {
			t.Errorf("max session %d: %v, want ErrInvalidDuration", seconds, err)
		}
	}

	attached, err := AttachRolePolicy("analysts", "read")
	if err != nil || len(attached.Policies) != 1 {
		t.Fatalf("attach: %+v, %v", attached, err)
	}
	if _, err := AttachRolePolicy("analysts", "missing"); !errors.Is(err, ErrPolicyNotFound) {
		t.Errorf("attach unknown policy: %v, want ErrPolicyNotFound", err)
	}
	if _, err := AttachRolePolicy("ghost", "read"); !errors.Is(err, ErrRoleNotFound) {
		t.Errorf("attach to unknown role: %v, want ErrRoleNotFound", err)
	}

	if err := DeletePolicy("read"); !errors.Is(err, ErrPolicyInUse) {
		t.Errorf("delete a policy attached to a role: %v, want ErrPolicyInUse", err)
	}
	if _, err := DetachRolePolicy("analysts", "read"); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if _, err := DetachRolePolicy("analysts", "read"); !errors.Is(err, ErrNotAttached) {
		t.Errorf("detach twice: %v, want ErrNotAttached", err)
	}
	if err := DeletePolicy("read"); err != nil {
		t.Errorf("delete a detached policy: %v", err)
	}

	roles, err := ListRoles()
	if err != nil || len(roles) != 1 {
		t.Fatalf("list = %+v, %v", roles, err)
	}
	if err := DeleteRole("analysts"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := GetRole("analysts"); !errors.Is(err, ErrRoleNotFound) {
		t.Errorf("get after delete: %v, want ErrRoleNotFound", err)
	}
}

func TestSetRoleTrustValidation(t *testing.T) {
	setup(t)
	if _, err := CreateRole("r", 0); err != nil {
		t.Fatalf("create role: %v", err)
	}

	tooMany := make([]TrustEntry, maxTrustEntries+1)
	for i := range tooMany {
		tooMany[i] = TrustEntry{Type: TrustTypeUser, Name: "alice"}
	}

	tests := []struct {
		name  string
		trust []TrustEntry
		ok    bool
	}{
		{name: "user", trust: []TrustEntry{{Type: "user", Name: "alice"}}, ok: true},
		{name: "oidc without claims", trust: []TrustEntry{{Type: "oidc", Provider: "keycloak"}}},
		{name: "oidc with an empty claim map", trust: []TrustEntry{{Type: "oidc", Provider: "keycloak", Claims: map[string][]string{}}}},
		{name: "oidc with claims", trust: []TrustEntry{{Type: "oidc", Provider: "keycloak", Claims: map[string][]string{"groups": {"a", "b"}}}}, ok: true},
		{name: "empty list clears the trust", trust: []TrustEntry{}, ok: true},
		{name: "unknown type", trust: []TrustEntry{{Type: "saml", Name: "x"}}},
		{name: "user without name", trust: []TrustEntry{{Type: "user"}}},
		{name: "user with invalid name", trust: []TrustEntry{{Type: "user", Name: "a b"}}},
		{name: "user with provider", trust: []TrustEntry{{Type: "user", Name: "a", Provider: "p"}}},
		{name: "oidc without provider", trust: []TrustEntry{{Type: "oidc"}}},
		{name: "oidc with name", trust: []TrustEntry{{Type: "oidc", Provider: "p", Name: "a"}}},
		{name: "claim without values", trust: []TrustEntry{{Type: "oidc", Provider: "p", Claims: map[string][]string{"groups": {}}}}},
		{name: "claim with empty value", trust: []TrustEntry{{Type: "oidc", Provider: "p", Claims: map[string][]string{"groups": {""}}}}},
		{name: "claim with empty name", trust: []TrustEntry{{Type: "oidc", Provider: "p", Claims: map[string][]string{"": {"a"}}}}},
		{name: "oversized value", trust: []TrustEntry{{Type: "oidc", Provider: "p", Claims: map[string][]string{"c": {strings.Repeat("a", maxClaimValueSize+1)}}}}},
		{name: "too many entries", trust: tooMany},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := SetRoleTrust("r", tc.trust)
			if tc.ok && err != nil {
				t.Fatalf("SetRoleTrust: %v", err)
			}
			if !tc.ok && !errors.Is(err, ErrInvalidTrust) {
				t.Fatalf("SetRoleTrust = %v, want ErrInvalidTrust", err)
			}
		})
	}

	if _, err := SetRoleTrust("ghost", nil); !errors.Is(err, ErrRoleNotFound) {
		t.Errorf("unknown role: %v, want ErrRoleNotFound", err)
	}
}

func TestTrustsUser(t *testing.T) {
	role := &Role{Trust: []TrustEntry{{Type: TrustTypeUser, Name: "alice"}, {Type: TrustTypeOIDC, Provider: "alice"}}}

	if !role.TrustsUser("alice") {
		t.Error("alice is trusted")
	}
	for _, name := range []string{"bob", "Alice", "alice ", "", "*"} {
		if role.TrustsUser(name) {
			t.Errorf("%q must not be trusted", name)
		}
	}
	if (&Role{}).TrustsUser("alice") {
		t.Error("a role without trust is not assumable")
	}
}

func TestMatchWebIdentity(t *testing.T) {
	claims := map[string]any{
		"sub":            "u1",
		"email":          "a@example.com",
		"email_verified": true,
		"groups":         []any{"dev", "ops"},
		"nested":         map[string]any{"a": "b"},
	}

	tests := []struct {
		name     string
		trust    []TrustEntry
		provider string
		want     bool
	}{
		{name: "a stored entry without claims fails closed", trust: []TrustEntry{{Type: "oidc", Provider: "kc"}}, provider: "kc"},
		{name: "other provider", trust: []TrustEntry{{Type: "oidc", Provider: "kc"}}, provider: "okta"},
		{name: "scalar claim match", trust: oidcTrust("kc", "email", "a@example.com"), provider: "kc", want: true},
		{name: "any of the allowed values", trust: oidcTrust("kc", "email", "x@example.com", "a@example.com"), provider: "kc", want: true},
		{name: "scalar claim mismatch", trust: oidcTrust("kc", "email", "b@example.com"), provider: "kc"},
		{name: "array claim matches by any element", trust: oidcTrust("kc", "groups", "ops"), provider: "kc", want: true},
		{name: "array claim without the value", trust: oidcTrust("kc", "groups", "admin"), provider: "kc"},
		{name: "exact comparison, no prefix", trust: oidcTrust("kc", "groups", "de"), provider: "kc"},
		{name: "exact comparison, case", trust: oidcTrust("kc", "groups", "DEV"), provider: "kc"},
		{name: "no wildcard star", trust: oidcTrust("kc", "email", "*"), provider: "kc"},
		{name: "no wildcard in value", trust: oidcTrust("kc", "email", "*@example.com"), provider: "kc"},
		{name: "no wildcard question mark", trust: oidcTrust("kc", "groups", "d?v"), provider: "kc"},
		{name: "missing claim", trust: oidcTrust("kc", "department", "eng"), provider: "kc"},
		{name: "object claim never matches", trust: oidcTrust("kc", "nested", "map[a:b]"), provider: "kc"},
		{name: "boolean claim compared as text", trust: oidcTrust("kc", "email_verified", "true"), provider: "kc", want: true},
		{
			name:     "every claim must match",
			trust:    []TrustEntry{{Type: "oidc", Provider: "kc", Claims: map[string][]string{"groups": {"dev"}, "email": {"b@example.com"}}}},
			provider: "kc",
		},
		{
			name:     "all claims matching",
			trust:    []TrustEntry{{Type: "oidc", Provider: "kc", Claims: map[string][]string{"groups": {"dev"}, "email": {"a@example.com"}}}},
			provider: "kc",
			want:     true,
		},
		{
			name:     "a second entry can match",
			trust:    append(oidcTrust("kc", "email", "nope"), oidcTrust("kc", "groups", "ops")...),
			provider: "kc",
			want:     true,
		},
		{name: "user entries never match a token", trust: []TrustEntry{{Type: "user", Name: "kc"}}, provider: "kc"},
		{name: "role without trust", trust: nil, provider: "kc"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, got := (&Role{Trust: tc.trust}).MatchWebIdentity(tc.provider, claims)
			if got != tc.want {
				t.Errorf("MatchWebIdentity = %v, want %v", got, tc.want)
			}
		})
	}
}

func oidcTrust(provider, claim string, values ...string) []TrustEntry {
	return []TrustEntry{{Type: TrustTypeOIDC, Provider: provider, Claims: map[string][]string{claim: values}}}
}

func TestMatchWebIdentityReportsDecidingClaims(t *testing.T) {
	role := &Role{Trust: oidcTrust("kc", "groups", "ops")}

	matched, ok := role.MatchWebIdentity("kc", map[string]any{"groups": []any{"dev", "ops"}})
	if !ok || len(matched["groups"]) != 2 {
		t.Errorf("matched = %v, %v", matched, ok)
	}
}

func TestTrustedProviders(t *testing.T) {
	role := &Role{Trust: []TrustEntry{
		{Type: TrustTypeUser, Name: "alice"},
		{Type: TrustTypeOIDC, Provider: "kc"},
		{Type: TrustTypeOIDC, Provider: "okta"},
		{Type: TrustTypeOIDC, Provider: "kc"},
	}}

	if got := strings.Join(role.TrustedProviders(), ","); got != "kc,okta" {
		t.Errorf("TrustedProviders = %q", got)
	}
}

func TestSessionPolicyNarrowsRolePolicies(t *testing.T) {
	setup(t)
	mustPolicy(t, "rw", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject","s3:PutObject"],"Resource":["arn:aws:s3:::alpha/*"]}]}`)
	if _, err := CreateRole("r", 0); err != nil {
		t.Fatalf("create role: %v", err)
	}
	if _, err := AttachRolePolicy("r", "rw"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	narrow := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject","s3:DeleteObject"],"Resource":["arn:aws:s3:::alpha/*"]}]}`
	denying := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"},{"Effect":"Deny","Action":"s3:GetObject","Resource":"arn:aws:s3:::alpha/secret/*"}]}`

	mustUser(t, "u")
	resolve := func(t *testing.T, sessionPolicy string) *Identity {
		t.Helper()
		issued, err := CreateSession(NewSession{Role: "r", SessionName: "s", Policy: []byte(sessionPolicy), Source: SessionSource{Type: SourceUser, User: "u"}, Now: time.Now(), Duration: time.Hour})
		if err != nil {
			t.Fatalf("create session: %v", err)
		}
		identity, err := ResolveSession(issued.AccessKeyID)
		if err != nil {
			t.Fatalf("resolve session: %v", err)
		}
		return identity
	}
	request := func(action, object string) policy.Request {
		return policy.Request{Principal: "HSTSX", Action: action, Resource: "arn:aws:s3:::alpha/" + object}
	}

	t.Run("without a session policy the role policies apply", func(t *testing.T) {
		identity := resolve(t, "")
		if identity.Evaluate(request("s3:PutObject", "a")) != policy.Allowed {
			t.Error("PutObject must be allowed by the role")
		}
	})

	t.Run("the intersection: allowed by both only", func(t *testing.T) {
		identity := resolve(t, narrow)
		if identity.Evaluate(request("s3:GetObject", "a")) != policy.Allowed {
			t.Error("GetObject is in both and must be allowed")
		}
		if identity.Evaluate(request("s3:PutObject", "a")) == policy.Allowed {
			t.Error("PutObject is not in the session policy and must not be allowed")
		}
		if identity.Evaluate(request("s3:DeleteObject", "a")) == policy.Allowed {
			t.Error("DeleteObject is not in the role and must not be allowed by the session policy alone")
		}
	})

	t.Run("a session policy Allow never widens", func(t *testing.T) {
		identity := resolve(t, `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}`)
		if identity.Evaluate(request("s3:PutBucketPolicy", "a")) == policy.Allowed {
			t.Error("an action outside the role policies must stay refused")
		}
		if identity.Evaluate(request("s3:PutObject", "a")) != policy.Allowed {
			t.Error("the role Allow stands when the session policy allows too")
		}
	})

	t.Run("a session policy Deny wins", func(t *testing.T) {
		identity := resolve(t, denying)
		if identity.Evaluate(request("s3:GetObject", "secret/x")) != policy.Denied {
			t.Error("the Deny of the session policy must win")
		}
		if identity.Evaluate(request("s3:GetObject", "open/x")) != policy.Allowed {
			t.Error("GetObject outside the denied prefix stays allowed")
		}
	})
}

func TestDeletingAUserRemovesItFromTheTrustOfRoles(t *testing.T) {
	setup(t)
	mustUser(t, "alice")
	mustUser(t, "bob")

	for _, name := range []string{"shared", "alice-only"} {
		if _, err := CreateRole(name, 0); err != nil {
			t.Fatalf("create role %s: %v", name, err)
		}
	}
	shared := append([]TrustEntry{{Type: TrustTypeUser, Name: "alice"}, {Type: TrustTypeUser, Name: "bob"}}, oidcTrust("kc", "groups", "ops")...)
	if _, err := SetRoleTrust("shared", shared); err != nil {
		t.Fatalf("set trust: %v", err)
	}
	if _, err := SetRoleTrust("alice-only", []TrustEntry{{Type: TrustTypeUser, Name: "alice"}}); err != nil {
		t.Fatalf("set trust: %v", err)
	}

	if err := DeleteUser("alice"); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	mustUser(t, "alice")

	for _, name := range []string{"shared", "alice-only"} {
		role, err := GetRole(name)
		if err != nil {
			t.Fatalf("role %s must survive the deletion of a trusted user: %v", name, err)
		}
		if role.TrustsUser("alice") {
			t.Errorf("a recreated user inherits the trust of role %s", name)
		}
	}

	shared2, _ := GetRole("shared")
	if !shared2.TrustsUser("bob") || len(shared2.TrustedProviders()) != 1 {
		t.Errorf("the other trust entries must stay: %+v", shared2.Trust)
	}
	if only, _ := GetRole("alice-only"); only.Trust == nil || len(only.Trust) != 0 {
		t.Errorf("a role left without trust must be empty, not nil: %#v", only.Trust)
	}
}
