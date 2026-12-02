package http

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/audit"
	"github.com/anclavehq/hangar/internal/service/iam"
)

const roleTrust = `{"trust":[{"type":"user","name":"alice"},{"type":"oidc","provider":"keycloak","claims":{"groups":["dev","ops"]}}]}`

func TestAdminIAMRoleLifecycle(t *testing.T) {
	s := newTestServer(t)

	created := s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"analysts","max_session_seconds":7200}`, http.StatusCreated)
	if created["name"] != "analysts" || created["max_session_seconds"] != 7200.0 {
		t.Fatalf("created = %v", created)
	}
	if trust, _ := created["trust"].([]any); trust == nil || len(trust) != 0 {
		t.Errorf("a new role has an empty trust list, got %v", created["trust"])
	}

	if dup := s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"analysts"}`, http.StatusConflict); dup["code"] != "RoleExists" {
		t.Errorf("duplicate code = %v", dup["code"])
	}
	if bad := s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"a b"}`, http.StatusBadRequest); bad["code"] != "InvalidArgument" {
		t.Errorf("invalid name code = %v", bad["code"])
	}
	if bad := s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"r","max_session_seconds":60}`, http.StatusBadRequest); bad["code"] != "InvalidArgument" {
		t.Errorf("session length below the minimum code = %v", bad["code"])
	}
	s.iamCall(t, http.MethodPost, "/admin/iam/roles", `nope`, http.StatusBadRequest)

	if defaulted := s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"plain"}`, http.StatusCreated); defaulted["max_session_seconds"] != 3600.0 {
		t.Errorf("default session length = %v", defaulted["max_session_seconds"])
	}

	if list := s.iamCall(t, http.MethodGet, "/admin/iam/roles", "", http.StatusOK); list["count"] != 2.0 {
		t.Errorf("list = %v", list)
	}
	if missing := s.iamCall(t, http.MethodGet, "/admin/iam/roles/ghost", "", http.StatusNotFound); missing["code"] != "RoleNotFound" {
		t.Errorf("missing code = %v", missing["code"])
	}

	s.iamCall(t, http.MethodDelete, "/admin/iam/roles/analysts", "", http.StatusNoContent)
	s.iamCall(t, http.MethodGet, "/admin/iam/roles/analysts", "", http.StatusNotFound)
	s.iamCall(t, http.MethodDelete, "/admin/iam/roles/analysts", "", http.StatusNotFound)
}

func TestAdminIAMRolePoliciesAndTrust(t *testing.T) {
	s := newTestServer(t)
	policyBody, _ := json.Marshal(map[string]any{"name": "photos-read", "document": json.RawMessage(iamReadPolicy)})
	s.iamCall(t, http.MethodPost, "/admin/iam/policies", string(policyBody), http.StatusCreated)
	s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"analysts"}`, http.StatusCreated)

	attached := s.iamCall(t, http.MethodPut, "/admin/iam/roles/analysts/policies/photos-read", "", http.StatusOK)
	if policies, _ := attached["policies"].([]any); len(policies) != 1 {
		t.Errorf("attached = %v", attached)
	}
	if missing := s.iamCall(t, http.MethodPut, "/admin/iam/roles/analysts/policies/ghost", "", http.StatusNotFound); missing["code"] != "PolicyNotFound" {
		t.Errorf("unknown policy code = %v", missing["code"])
	}
	if inUse := s.iamCall(t, http.MethodDelete, "/admin/iam/policies/photos-read", "", http.StatusConflict); inUse["code"] != "PolicyInUse" {
		t.Errorf("a policy attached to a role must be in use, got %v", inUse["code"])
	}

	withTrust := s.iamCall(t, http.MethodPut, "/admin/iam/roles/analysts/trust", roleTrust, http.StatusOK)
	if trust, _ := withTrust["trust"].([]any); len(trust) != 2 {
		t.Errorf("trust = %v", withTrust["trust"])
	}

	for name, body := range map[string]string{
		"unknown type":        `{"trust":[{"type":"saml","name":"x"}]}`,
		"unknown field":       `{"trust":[{"type":"user","name":"alice","wildcard":"*"}]}`,
		"empty claim":         `{"trust":[{"type":"oidc","provider":"k","claims":{"groups":[]}}]}`,
		"oidc without claims": `{"trust":[{"type":"oidc","provider":"k"}]}`,
		"not json":            `nope`,
	} {
		if got := s.iamCall(t, http.MethodPut, "/admin/iam/roles/analysts/trust", body, http.StatusBadRequest); got["code"] == nil {
			t.Errorf("%s: %v", name, got)
		}
	}
	s.iamCall(t, http.MethodPut, "/admin/iam/roles/ghost/trust", `{"trust":[]}`, http.StatusNotFound)

	s.iamCall(t, http.MethodDelete, "/admin/iam/roles/analysts/policies/photos-read", "", http.StatusOK)
	s.iamCall(t, http.MethodDelete, "/admin/iam/roles/analysts/policies/photos-read", "", http.StatusNotFound)
	s.iamCall(t, http.MethodDelete, "/admin/iam/policies/photos-read", "", http.StatusNoContent)
}

func TestAdminIAMSessions(t *testing.T) {
	s := newTestServer(t)
	s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"analysts"}`, http.StatusCreated)

	issued, err := iam.CreateSession(iam.NewSession{
		Role:        "analysts",
		SessionName: "alice-session",
		Source:      iam.SessionSource{Type: iam.SourceOIDC, Provider: "keycloak", Subject: "u1", Claims: map[string][]string{"groups": {"dev"}}},
		Now:         time.Now(),
		Duration:    time.Hour,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	resp := s.do(t, http.MethodGet, "/admin/iam/sessions", nil, "")
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	listing := string(raw)

	for _, forbidden := range []string{issued.SecretKey, issued.Token, "secret_key", "token_hash", "TokenHash"} {
		if strings.Contains(listing, forbidden) {
			t.Errorf("the session listing exposes %q", forbidden)
		}
	}
	for _, want := range []string{issued.AccessKeyID, `"role":"analysts"`, `"session_name":"alice-session"`, `"provider":"keycloak"`, `"subject":"u1"`} {
		if !strings.Contains(listing, want) {
			t.Errorf("the session listing lacks %s: %s", want, listing)
		}
	}

	s.iamCall(t, http.MethodDelete, "/admin/iam/sessions/"+issued.AccessKeyID, "", http.StatusNoContent)
	if missing := s.iamCall(t, http.MethodDelete, "/admin/iam/sessions/"+issued.AccessKeyID, "", http.StatusNotFound); missing["code"] != "SessionNotFound" {
		t.Errorf("revoke twice code = %v", missing["code"])
	}
	if list := s.iamCall(t, http.MethodGet, "/admin/iam/sessions", "", http.StatusOK); list["count"] != 0.0 {
		t.Errorf("sessions after the revocation = %v", list)
	}
}

func TestAdminIAMRoleChangesAreAudited(t *testing.T) {
	s := newTestServer(t)
	if err := audit.Init(audit.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "audit.jsonl")}); err != nil {
		t.Fatalf("audit init: %v", err)
	}
	t.Cleanup(func() { _ = audit.Close() })

	policyBody, _ := json.Marshal(map[string]any{"name": "photos-read", "document": json.RawMessage(iamReadPolicy)})
	s.iamCall(t, http.MethodPost, "/admin/iam/policies", string(policyBody), http.StatusCreated)

	steps := []struct {
		method, path, body string
		status             int
		action, target     string
		result             string
	}{
		{http.MethodPost, "/admin/iam/roles", `{"name":"analysts"}`, http.StatusCreated, "iam.role.create", "analysts", audit.ResultSuccess},
		{http.MethodPost, "/admin/iam/roles", `{"name":"analysts"}`, http.StatusConflict, "iam.role.create", "analysts", audit.ResultError},
		{http.MethodPut, "/admin/iam/roles/analysts/policies/photos-read", "", http.StatusOK, "iam.role.policy.attach", "analysts/photos-read", audit.ResultSuccess},
		{http.MethodPut, "/admin/iam/roles/analysts/trust", roleTrust, http.StatusOK, "iam.role.trust.set", "analysts", audit.ResultSuccess},
		{http.MethodPut, "/admin/iam/roles/analysts/trust", `{"trust":[{"type":"x"}]}`, http.StatusBadRequest, "iam.role.trust.set", "analysts", audit.ResultError},
		{http.MethodDelete, "/admin/iam/roles/analysts/policies/photos-read", "", http.StatusOK, "iam.role.policy.detach", "analysts/photos-read", audit.ResultSuccess},
		{http.MethodDelete, "/admin/iam/roles/analysts", "", http.StatusNoContent, "iam.role.delete", "analysts", audit.ResultSuccess},
	}

	for _, step := range steps {
		s.iamCall(t, step.method, step.path, step.body, step.status)

		events, err := audit.Tail(1)
		if err != nil || len(events) == 0 {
			t.Fatalf("%s %s: audit tail %v, %v", step.method, step.path, events, err)
		}
		last := events[len(events)-1]
		if last.Action != step.action || last.Target != step.target || last.Result != step.result {
			t.Errorf("%s %s: event %+v, want %s %s %s", step.method, step.path, last, step.action, step.target, step.result)
		}
	}

	s.iamCall(t, http.MethodPost, "/admin/iam/roles", `{"name":"again"}`, http.StatusCreated)
	issued, err := iam.CreateSession(iam.NewSession{Role: "again", SessionName: "s1", Now: time.Now(), Duration: time.Hour})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	s.iamCall(t, http.MethodDelete, "/admin/iam/sessions/"+issued.AccessKeyID, "", http.StatusNoContent)
	events, _ := audit.Tail(1)
	if last := events[len(events)-1]; last.Action != "iam.session.revoke" || last.Target != issued.AccessKeyID || last.Result != audit.ResultSuccess {
		t.Errorf("revocation event = %+v", last)
	}
}
