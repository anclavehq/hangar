package http

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/audit"
)

const iamReadPolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:GetObject"],"Resource":["arn:aws:s3:::photos/*"]}]}`

func (s *testServer) iamCall(t *testing.T, method, path, body string, wantStatus int) map[string]any {
	t.Helper()

	resp := s.do(t, method, path, strings.NewReader(body), "application/json")
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, resp.StatusCode, wantStatus, raw)
	}

	var doc map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
	}
	return doc
}

func TestAdminIAMUserLifecycle(t *testing.T) {
	s := newTestServer(t)

	created := s.iamCall(t, http.MethodPost, "/admin/iam/users", `{"name":"alice"}`, http.StatusCreated)
	if created["name"] != "alice" || created["disabled"] != false {
		t.Fatalf("created = %v", created)
	}

	if dup := s.iamCall(t, http.MethodPost, "/admin/iam/users", `{"name":"alice"}`, http.StatusConflict); dup["code"] != "UserExists" {
		t.Errorf("duplicate code = %v", dup["code"])
	}
	if bad := s.iamCall(t, http.MethodPost, "/admin/iam/users", `{"name":"a b"}`, http.StatusBadRequest); bad["code"] != "InvalidArgument" {
		t.Errorf("invalid name code = %v", bad["code"])
	}
	s.iamCall(t, http.MethodPost, "/admin/iam/users", `nope`, http.StatusBadRequest)

	list := s.iamCall(t, http.MethodGet, "/admin/iam/users", "", http.StatusOK)
	if list["count"] != 1.0 {
		t.Errorf("list = %v", list)
	}

	if disabled := s.iamCall(t, http.MethodPost, "/admin/iam/users/alice/disable", "", http.StatusOK); disabled["disabled"] != true {
		t.Errorf("disable = %v", disabled)
	}
	if enabled := s.iamCall(t, http.MethodPost, "/admin/iam/users/alice/enable", "", http.StatusOK); enabled["disabled"] != false {
		t.Errorf("enable = %v", enabled)
	}

	if missing := s.iamCall(t, http.MethodGet, "/admin/iam/users/ghost", "", http.StatusNotFound); missing["code"] != "UserNotFound" {
		t.Errorf("missing code = %v", missing["code"])
	}

	s.iamCall(t, http.MethodDelete, "/admin/iam/users/alice", "", http.StatusNoContent)
	s.iamCall(t, http.MethodGet, "/admin/iam/users/alice", "", http.StatusNotFound)
}

func TestAdminIAMNamesWithEscapedCharacters(t *testing.T) {
	s := newTestServer(t)
	name := "a+b=c,d@e"

	s.iamCall(t, http.MethodPost, "/admin/iam/users", `{"name":"`+name+`"}`, http.StatusCreated)

	got := s.iamCall(t, http.MethodGet, "/admin/iam/users/"+url.PathEscape(name), "", http.StatusOK)
	if got["name"] != name {
		t.Errorf("get by escaped path = %v", got)
	}
}

func TestAdminIAMPolicyAttachAndDelete(t *testing.T) {
	s := newTestServer(t)
	s.iamCall(t, http.MethodPost, "/admin/iam/users", `{"name":"alice"}`, http.StatusCreated)

	body, _ := json.Marshal(map[string]any{"name": "photos-read", "document": json.RawMessage(iamReadPolicy)})
	s.iamCall(t, http.MethodPost, "/admin/iam/policies", string(body), http.StatusCreated)
	if dup := s.iamCall(t, http.MethodPost, "/admin/iam/policies", string(body), http.StatusConflict); dup["code"] != "PolicyExists" {
		t.Errorf("duplicate code = %v", dup["code"])
	}

	principal, _ := json.Marshal(map[string]any{"name": "bad", "document": json.RawMessage(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"*"}]}`)})
	if bad := s.iamCall(t, http.MethodPost, "/admin/iam/policies", string(principal), http.StatusBadRequest); bad["code"] != "MalformedPolicy" {
		t.Errorf("principal policy code = %v", bad["code"])
	}

	got := s.iamCall(t, http.MethodGet, "/admin/iam/policies/photos-read", "", http.StatusOK)
	if got["name"] != "photos-read" || got["document"] == nil {
		t.Errorf("get = %v", got)
	}
	if list := s.iamCall(t, http.MethodGet, "/admin/iam/policies", "", http.StatusOK); list["count"] != 1.0 {
		t.Errorf("list = %v", list)
	}

	update, _ := json.Marshal(map[string]any{"document": json.RawMessage(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::docs/*"}]}`)})
	if updated := s.iamCall(t, http.MethodPut, "/admin/iam/policies/photos-read", string(update), http.StatusOK); !strings.Contains(fmt.Sprint(updated["document"]), "docs") {
		t.Errorf("updated = %v", updated)
	}
	if missing := s.iamCall(t, http.MethodPut, "/admin/iam/policies/nope", string(update), http.StatusNotFound); missing["code"] != "PolicyNotFound" {
		t.Errorf("update of an unknown policy code = %v", missing["code"])
	}
	if bad := s.iamCall(t, http.MethodPut, "/admin/iam/policies/photos-read", `{"document":{"Statement":"x"}}`, http.StatusBadRequest); bad["code"] != "MalformedPolicy" {
		t.Errorf("malformed update code = %v", bad["code"])
	}

	attached := s.iamCall(t, http.MethodPut, "/admin/iam/users/alice/policies/photos-read", "", http.StatusOK)
	if policies, _ := attached["policies"].([]any); len(policies) != 1 {
		t.Errorf("attached = %v", attached)
	}
	if missing := s.iamCall(t, http.MethodPut, "/admin/iam/users/alice/policies/nope", "", http.StatusNotFound); missing["code"] != "PolicyNotFound" {
		t.Errorf("unknown policy code = %v", missing["code"])
	}

	if inUse := s.iamCall(t, http.MethodDelete, "/admin/iam/policies/photos-read", "", http.StatusConflict); inUse["code"] != "PolicyInUse" {
		t.Errorf("in-use code = %v", inUse["code"])
	}

	s.iamCall(t, http.MethodDelete, "/admin/iam/users/alice/policies/photos-read", "", http.StatusOK)
	s.iamCall(t, http.MethodDelete, "/admin/iam/users/alice/policies/photos-read", "", http.StatusNotFound)
	s.iamCall(t, http.MethodDelete, "/admin/iam/policies/photos-read", "", http.StatusNoContent)
}

func TestAdminIAMGroups(t *testing.T) {
	s := newTestServer(t)
	s.iamCall(t, http.MethodPost, "/admin/iam/users", `{"name":"alice"}`, http.StatusCreated)
	body, _ := json.Marshal(map[string]any{"name": "photos-read", "document": json.RawMessage(iamReadPolicy)})
	s.iamCall(t, http.MethodPost, "/admin/iam/policies", string(body), http.StatusCreated)

	s.iamCall(t, http.MethodPost, "/admin/iam/groups", `{"name":"team"}`, http.StatusCreated)
	s.iamCall(t, http.MethodPost, "/admin/iam/groups", `{"name":"team"}`, http.StatusConflict)

	group := s.iamCall(t, http.MethodPut, "/admin/iam/groups/team/members/alice", "", http.StatusOK)
	if members, _ := group["members"].([]any); len(members) != 1 || members[0] != "alice" {
		t.Errorf("members = %v", group["members"])
	}
	s.iamCall(t, http.MethodPut, "/admin/iam/groups/team/members/ghost", "", http.StatusNotFound)

	group = s.iamCall(t, http.MethodPut, "/admin/iam/groups/team/policies/photos-read", "", http.StatusOK)
	if policies, _ := group["policies"].([]any); len(policies) != 1 {
		t.Errorf("policies = %v", group["policies"])
	}
	s.iamCall(t, http.MethodDelete, "/admin/iam/policies/photos-read", "", http.StatusConflict)

	user := s.iamCall(t, http.MethodGet, "/admin/iam/users/alice", "", http.StatusOK)
	if groups, _ := user["groups"].([]any); len(groups) != 1 || groups[0] != "team" {
		t.Errorf("user groups = %v", user["groups"])
	}

	s.iamCall(t, http.MethodDelete, "/admin/iam/groups/team/members/alice", "", http.StatusOK)
	s.iamCall(t, http.MethodDelete, "/admin/iam/groups/team/members/alice", "", http.StatusNotFound)
	s.iamCall(t, http.MethodDelete, "/admin/iam/groups/team/policies/photos-read", "", http.StatusOK)

	if list := s.iamCall(t, http.MethodGet, "/admin/iam/groups", "", http.StatusOK); list["count"] != 1.0 {
		t.Errorf("list = %v", list)
	}
	s.iamCall(t, http.MethodDelete, "/admin/iam/groups/team", "", http.StatusNoContent)
	s.iamCall(t, http.MethodGet, "/admin/iam/groups/team", "", http.StatusNotFound)
}

func TestAdminUserKeys(t *testing.T) {
	s := newTestServer(t)

	s.iamCall(t, http.MethodPost, "/admin/s3keys", `{"user":"ghost"}`, http.StatusNotFound)
	s.iamCall(t, http.MethodPost, "/admin/s3keys", `{"user":"alice","permissions":["read"]}`, http.StatusBadRequest)
	s.iamCall(t, http.MethodPost, "/admin/s3keys", `{"user":"alice","buckets":["photos"]}`, http.StatusBadRequest)

	s.iamCall(t, http.MethodPost, "/admin/iam/users", `{"name":"alice"}`, http.StatusCreated)
	key := s.iamCall(t, http.MethodPost, "/admin/s3keys", `{"user":"alice"}`, http.StatusCreated)
	if key["user"] != "alice" || key["secret_key"] == "" || key["access_key_id"] == "" {
		t.Fatalf("user key = %v", key)
	}

	id := key["access_key_id"].(string)
	s.iamCall(t, http.MethodPatch, "/admin/s3keys/"+id, `{"permissions":["admin"]}`, http.StatusBadRequest)

	keys := s.iamCall(t, http.MethodGet, "/admin/s3keys", "", http.StatusOK)
	listed, _ := keys["keys"].([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["user"] != "alice" {
		t.Errorf("listed keys = %v", keys)
	}

	s.iamCall(t, http.MethodDelete, "/admin/iam/users/alice", "", http.StatusNoContent)
	keys = s.iamCall(t, http.MethodGet, "/admin/s3keys", "", http.StatusOK)
	if keys["count"] != 0.0 {
		t.Errorf("keys after the user is deleted = %v", keys)
	}
}

func TestAdminIAMChangesAreAudited(t *testing.T) {
	s := newTestServer(t)
	if err := audit.Init(audit.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "audit.jsonl")}); err != nil {
		t.Fatalf("audit init: %v", err)
	}
	t.Cleanup(func() { _ = audit.Close() })

	policyBody, _ := json.Marshal(map[string]any{"name": "photos-read", "document": json.RawMessage(iamReadPolicy)})

	steps := []struct {
		method, path, body string
		status             int
		action, target     string
		result             string
	}{
		{http.MethodPost, "/admin/iam/users", `{"name":"alice"}`, http.StatusCreated, "iam.user.create", "alice", audit.ResultSuccess},
		{http.MethodPost, "/admin/iam/users", `{"name":"alice"}`, http.StatusConflict, "iam.user.create", "alice", audit.ResultError},
		{http.MethodPost, "/admin/iam/policies", string(policyBody), http.StatusCreated, "iam.policy.create", "photos-read", audit.ResultSuccess},
		{http.MethodPut, "/admin/iam/users/alice/policies/photos-read", "", http.StatusOK, "iam.user.policy.attach", "alice/photos-read", audit.ResultSuccess},
		{http.MethodPost, "/admin/iam/groups", `{"name":"team"}`, http.StatusCreated, "iam.group.create", "team", audit.ResultSuccess},
		{http.MethodPut, "/admin/iam/groups/team/members/alice", "", http.StatusOK, "iam.group.member.add", "team/alice", audit.ResultSuccess},
		{http.MethodPost, "/admin/iam/users/alice/disable", "", http.StatusOK, "iam.user.disable", "alice", audit.ResultSuccess},
		{http.MethodPost, "/admin/s3keys", `{"user":"alice"}`, http.StatusCreated, "iam.user.key.create", "alice", audit.ResultSuccess},
		{http.MethodDelete, "/admin/iam/users/alice", "", http.StatusNoContent, "iam.user.delete", "alice", audit.ResultSuccess},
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
}
