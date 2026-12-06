package http

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestAdminErrorStatuses(t *testing.T) {
	tooManyTags := make([]map[string]string, 0, 60)
	for i := range 60 {
		tooManyTags = append(tooManyTags, map[string]string{"key": fmt.Sprintf("k%d", i), "value": "v"})
	}
	tagsBody, _ := json.Marshal(tooManyTags)

	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		wantStatus int
		wantError  string
	}{
		{name: "quota on a missing bucket", method: http.MethodPut, path: "/admin/buckets/ghost/quota", body: `{"max_bytes":1}`, wantStatus: http.StatusNotFound, wantError: "bucket not found"},
		{name: "versioning on a missing bucket", method: http.MethodPut, path: "/admin/buckets/ghost/versioning", body: `{"enabled":true}`, wantStatus: http.StatusNotFound, wantError: "bucket not found"},
		{name: "cors on a missing bucket", method: http.MethodPut, path: "/admin/buckets/ghost/cors", body: `{"rules":[]}`, wantStatus: http.StatusNotFound, wantError: "bucket not found"},
		{name: "negative quota", method: http.MethodPut, path: "/admin/buckets/errs/quota", body: `{"max_bytes":-1}`, wantStatus: http.StatusBadRequest, wantError: "quota values must be >= 0"},
		{name: "too many tags", method: http.MethodPut, path: "/admin/buckets/errs/tagging", body: string(tagsBody), wantStatus: http.StatusBadRequest, wantError: "too many tags"},
		{name: "logging to a missing bucket", method: http.MethodPut, path: "/admin/buckets/errs/logging", body: `{"target_bucket":"ghost"}`, wantStatus: http.StatusBadRequest, wantError: "target bucket ghost does not exist"},
		{name: "duplicate bucket", method: http.MethodPut, path: "/admin/buckets/errs", wantStatus: http.StatusConflict, wantError: "bucket already exists"},
		{name: "missing s3 key", method: http.MethodDelete, path: "/admin/s3keys/AKIAMISSING", wantStatus: http.StatusNotFound, wantError: "s3 key not found"},
		{name: "cluster layout outside cluster mode", method: http.MethodPut, path: "/admin/cluster/layout", body: `{"version":1}`, wantStatus: http.StatusServiceUnavailable, wantError: "cluster mode disabled"},
		{name: "cluster backup outside cluster mode", method: http.MethodPost, path: "/admin/cluster/backup", body: `{"dir":"/backups"}`, wantStatus: http.StatusServiceUnavailable, wantError: "cluster mode disabled"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			s.createBucket(t, "errs")

			var body io.Reader
			if tt.body != "" {
				body = strings.NewReader(tt.body)
			}
			resp := s.do(t, tt.method, tt.path, body, "application/json")

			var out struct {
				Error string `json:"error"`
			}
			raw := readBody(t, resp)
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatalf("decode %s: %v", raw, err)
			}
			if resp.StatusCode != tt.wantStatus || !strings.Contains(out.Error, tt.wantError) {
				t.Fatalf("status=%d error=%q, want %d with %q", resp.StatusCode, out.Error, tt.wantStatus, tt.wantError)
			}
		})
	}
}
