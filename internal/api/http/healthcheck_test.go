package http

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
)

func TestDeepHealthCheck(t *testing.T) {
	s := newTestServer(t)
	resp := s.do(t, http.MethodGet, "/status", nil, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	var out struct {
		Status string `json:"status"`
		DB     bool   `json:"db"`
		Checks []struct {
			Name string `json:"name"`
			OK   bool   `json:"ok"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Status != "ok" {
		t.Fatalf("status=%s want=ok", out.Status)
	}
	if !out.DB {
		t.Fatalf("db check should pass")
	}
	if len(out.Checks) == 0 {
		t.Fatalf("expected checks present")
	}
}

func TestStatusDetailsRequireAdminToken(t *testing.T) {
	const adminToken = "status-admin-token-0123456789abcdef"

	tests := []struct {
		name        string
		header      string
		wantDetails bool
	}{
		{name: "anonymous gets the minimal answer", header: ""},
		{name: "wrong token gets the minimal answer", header: "Bearer wrong"},
		{name: "token without bearer scheme gets the minimal answer", header: adminToken},
		{name: "admin token gets the details", header: "Bearer " + adminToken, wantDetails: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			config.SetAdminTokenForTest(adminToken)
			t.Cleanup(func() { config.SetAdminTokenForTest("") })

			req, err := http.NewRequest(http.MethodGet, s.url+"/status", nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("status: %v", err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status code=%d want 200", resp.StatusCode)
			}

			var out map[string]any
			if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if out["status"] != "ok" || out["version"] == "" || out["version"] == nil {
				t.Fatalf("status=%v version=%v want ok and a version", out["status"], out["version"])
			}

			_, hasDetails := out["checks"]
			if hasDetails != tt.wantDetails {
				t.Fatalf("details present=%v want %v: %v", hasDetails, tt.wantDetails, out)
			}
			if !tt.wantDetails && len(out) != 2 {
				t.Fatalf("anonymous answer has fields %v, want only status and version", out)
			}
		})
	}
}

func TestStatusReportsAFailingDatabaseToEveryCaller(t *testing.T) {
	const adminToken = "status-admin-token-0123456789abcdef"

	tests := []struct {
		name        string
		header      string
		wantCode    int
		wantDetails bool
	}{
		{name: "anonymous gets degraded without details", wantCode: http.StatusServiceUnavailable},
		{name: "admin gets the failing check", header: "Bearer " + adminToken, wantCode: http.StatusOK, wantDetails: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			config.SetAdminTokenForTest(adminToken)
			t.Cleanup(func() { config.SetAdminTokenForTest("") })

			if err := database.LocalStore().Close(); err != nil {
				t.Fatalf("close database: %v", err)
			}

			req, err := http.NewRequest(http.MethodGet, s.url+"/status", nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("status: %v", err)
			}
			if resp.StatusCode != tt.wantCode {
				t.Fatalf("status code=%d want %d", resp.StatusCode, tt.wantCode)
			}

			var out map[string]any
			if err := json.Unmarshal(readBody(t, resp), &out); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if out["status"] != "degraded" {
				t.Fatalf("status=%v want degraded", out["status"])
			}

			_, hasDetails := out["checks"]
			if hasDetails != tt.wantDetails {
				t.Fatalf("details present=%v want %v: %v", hasDetails, tt.wantDetails, out)
			}
			if !tt.wantDetails && len(out) != 2 {
				t.Fatalf("anonymous answer has fields %v, want only status and version", out)
			}
		})
	}
}

func TestStatusWithAStaleTokenDoesNotThrottleTheAdminAPI(t *testing.T) {
	s := newTestServer(t)
	config.SetAdminTokenForTest("status-admin-token-0123456789abcdef")
	t.Cleanup(func() { config.SetAdminTokenForTest("") })

	get := func(path string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, s.url+path, nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer stale-token")

		resp, err := s.client.Do(req)
		if err != nil {
			t.Fatalf("get %s: %v", path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	for range 30 {
		if code := get("/status"); code != http.StatusOK {
			t.Fatalf("status code=%d want 200", code)
		}
	}

	if code := get("/admin/buckets"); code != http.StatusUnauthorized {
		t.Fatalf("admin code=%d want 401", code)
	}
}
