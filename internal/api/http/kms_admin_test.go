package http

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
)

type kmsKeyJSON struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	Enabled     bool   `json:"enabled"`
	CreatedAt   int64  `json:"created_at"`
}

func enableAdminMasterKey(t *testing.T) {
	t.Helper()
	config.SetMasterKeyForTest(bytes.Repeat([]byte{4}, 32))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })
}

func decodeKMSKey(t *testing.T, resp *http.Response) kmsKeyJSON {
	t.Helper()
	defer resp.Body.Close()

	var k kmsKeyJSON
	if err := json.NewDecoder(resp.Body).Decode(&k); err != nil {
		t.Fatalf("decode kms key: %v", err)
	}
	return k
}

func TestAdminKMSKeyLifecycle(t *testing.T) {
	s := newTestServer(t)
	enableAdminMasterKey(t)

	body, _ := json.Marshal(map[string]any{"id": "team/app", "description": "app data"})
	resp := s.do(t, http.MethodPost, "/admin/kms/keys", bytes.NewReader(body), "application/json")
	if resp.StatusCode != http.StatusCreated {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("create: %d %s", resp.StatusCode, raw)
	}
	created := decodeKMSKey(t, resp)
	if created.ID != "team/app" || created.Description != "app data" || !created.Enabled || created.CreatedAt == 0 {
		t.Fatalf("created=%+v", created)
	}

	resp = s.do(t, http.MethodPost, "/admin/kms/keys", nil, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create generated: %d", resp.StatusCode)
	}
	if generated := decodeKMSKey(t, resp); generated.ID == "" {
		t.Fatal("generated key has no id")
	}

	escaped := "/admin/kms/keys/" + url.PathEscape("team/app")

	steps := []struct {
		name        string
		path        string
		wantEnabled bool
	}{
		{name: "disable", path: escaped + "/disable", wantEnabled: false},
		{name: "enable", path: escaped + "/enable", wantEnabled: true},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			resp := s.do(t, http.MethodPost, step.path, nil, "")
			if resp.StatusCode != http.StatusOK {
				raw, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				t.Fatalf("%s: %d %s", step.name, resp.StatusCode, raw)
			}
			if k := decodeKMSKey(t, resp); k.ID != "team/app" || k.Enabled != step.wantEnabled {
				t.Fatalf("%s: key=%+v", step.name, k)
			}
		})
	}

	resp = s.do(t, http.MethodGet, "/admin/kms/keys", nil, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list: %d", resp.StatusCode)
	}
	var listed struct {
		Keys []kmsKeyJSON `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listed); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listed.Keys) != 2 {
		t.Fatalf("keys=%+v", listed.Keys)
	}
}

func TestAdminKMSKeyErrors(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		body       any
		noMaster   bool
		wantStatus int
	}{
		{name: "duplicate id", method: http.MethodPost, path: "/admin/kms/keys", body: map[string]any{"id": "dup"}, wantStatus: http.StatusConflict},
		{name: "invalid id", method: http.MethodPost, path: "/admin/kms/keys", body: map[string]any{"id": "bad key"}, wantStatus: http.StatusBadRequest},
		{name: "master key missing", method: http.MethodPost, path: "/admin/kms/keys", body: map[string]any{"id": "nomaster"}, noMaster: true, wantStatus: http.StatusServiceUnavailable},
		{name: "enable unknown", method: http.MethodPost, path: "/admin/kms/keys/missing/enable", wantStatus: http.StatusNotFound},
		{name: "disable unknown", method: http.MethodPost, path: "/admin/kms/keys/missing/disable", wantStatus: http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			enableAdminMasterKey(t)

			seed, _ := json.Marshal(map[string]any{"id": "dup"})
			if resp := s.do(t, http.MethodPost, "/admin/kms/keys", bytes.NewReader(seed), "application/json"); resp.StatusCode != http.StatusCreated {
				t.Fatalf("seed: %d", resp.StatusCode)
			}
			if tt.noMaster {
				config.SetMasterKeyForTest(nil)
			}

			var body io.Reader
			if tt.body != nil {
				raw, _ := json.Marshal(tt.body)
				body = bytes.NewReader(raw)
			}

			resp := s.do(t, tt.method, tt.path, body, "application/json")
			resp.Body.Close()
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want %d", resp.StatusCode, tt.wantStatus)
			}
		})
	}
}

func TestAdminBucketEncryptionKMS(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "enckms")

	body, _ := json.Marshal(map[string]any{"algorithm": "aws:kms", "kms_key_id": "alias/app", "bucket_key_enabled": true})
	resp := s.do(t, http.MethodPut, "/admin/buckets/enckms/encryption", bytes.NewReader(body), "application/json")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("set: %d %s", resp.StatusCode, raw)
	}

	var out struct {
		Algorithm        string `json:"algorithm"`
		KMSKeyID         string `json:"kms_key_id"`
		BucketKeyEnabled bool   `json:"bucket_key_enabled"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Algorithm != "aws:kms" || out.KMSKeyID != "app" || !out.BucketKeyEnabled {
		t.Fatalf("encryption=%+v", out)
	}
}
