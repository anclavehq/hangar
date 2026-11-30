package http

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

var bucketFields = map[string]any{
	"public":                false,
	"max_bytes":             0.0,
	"max_objects":           0.0,
	"versioning_enabled":    false,
	"versioning_configured": false,
	"object_lock_enabled":   false,
	"has_policy":            false,
	"emit_events":           false,
	"has_replication":       false,
}

func decodeObject(t *testing.T, resp *http.Response, wantStatus int) map[string]any {
	t.Helper()
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("status=%d want %d body=%s", resp.StatusCode, wantStatus, raw)
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return doc
}

func assertFields(t *testing.T, where string, doc map[string]any, want map[string]any) {
	t.Helper()

	for field, value := range want {
		got, ok := doc[field]
		if !ok {
			t.Errorf("%s: field %q missing from %v", where, field, doc)
			continue
		}
		if got != value {
			t.Errorf("%s: %s = %v, want %v", where, field, got, value)
		}
	}
}

func TestFreshBucketJSONHasEveryField(t *testing.T) {
	s := newTestServer(t)

	created := decodeObject(t, s.do(t, http.MethodPut, "/admin/buckets/fresh", nil, ""), http.StatusCreated)
	assertFields(t, "create", created, bucketFields)

	assertFields(t, "get", decodeObject(t, s.do(t, http.MethodGet, "/admin/buckets/fresh", nil, ""), http.StatusOK), bucketFields)

	public := decodeObject(t, s.do(t, http.MethodPut, "/admin/buckets/fresh/public", strings.NewReader(`{"public": false}`), "application/json"), http.StatusOK)
	assertFields(t, "public", public, bucketFields)

	quota := decodeObject(t, s.do(t, http.MethodPut, "/admin/buckets/fresh/quota", strings.NewReader(`{"max_bytes": 0, "max_objects": 0}`), "application/json"), http.StatusOK)
	assertFields(t, "quota", quota, bucketFields)

	list := decodeObject(t, s.do(t, http.MethodGet, "/admin/buckets", nil, ""), http.StatusOK)
	buckets, ok := list["buckets"].([]any)
	if !ok || len(buckets) != 1 {
		t.Fatalf("list = %v, want one bucket", list)
	}
	assertFields(t, "list", buckets[0].(map[string]any), bucketFields)
}

func TestAdminResourcesKeepTheirZeroFields(t *testing.T) {
	s := newTestServer(t)
	enableAdminMasterKey(t)

	key := decodeObject(t, s.do(t, http.MethodPost, "/admin/kms/keys", strings.NewReader(`{"id": "plain"}`), "application/json"), http.StatusCreated)
	assertFields(t, "kms key", key, map[string]any{"description": ""})
	if _, ok := key["latest_version"]; !ok {
		t.Errorf("kms key: field latest_version missing from %v", key)
	}

	rewrap := decodeObject(t, s.do(t, http.MethodGet, "/admin/kms/rewrap", nil, ""), http.StatusOK)
	assertFields(t, "rewrap", rewrap, map[string]any{"bucket": "", "last_error": "", "started_at": 0.0, "finished_at": 0.0})

	decodeObject(t, s.do(t, http.MethodPost, "/admin/s3keys", strings.NewReader(`{"permissions": ["read"]}`), "application/json"), http.StatusCreated)
	keys := decodeObject(t, s.do(t, http.MethodGet, "/admin/s3keys", nil, ""), http.StatusOK)
	list, ok := keys["keys"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("s3 keys = %v, want one key", keys)
	}
	assertFields(t, "s3 key", list[0].(map[string]any), map[string]any{"buckets_revoked": false})

	decodeObject(t, s.do(t, http.MethodPut, "/admin/buckets/enc", nil, ""), http.StatusCreated)
	enc := decodeObject(t, s.do(t, http.MethodPut, "/admin/buckets/enc/encryption", strings.NewReader(`{"algorithm": "AES256"}`), "application/json"), http.StatusOK)
	assertFields(t, "encryption", enc, map[string]any{"bucket_key_enabled": false})
}
