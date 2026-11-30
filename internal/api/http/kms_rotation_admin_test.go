package http

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/object"
)

func decodeJSON(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	defer resp.Body.Close()

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decode: %v", err)
	}
}

func TestAdminKMSRotateAndShow(t *testing.T) {
	s := newTestServer(t)
	enableAdminMasterKey(t)

	resp := s.do(t, http.MethodPost, "/admin/kms/keys", strings.NewReader(`{"id":"team/app"}`), "application/json")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d", resp.StatusCode)
	}
	resp.Body.Close()

	path := "/admin/kms/keys/" + url.PathEscape("team/app")
	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantLatest int64
	}{
		{name: "show", method: http.MethodGet, path: path, wantStatus: http.StatusOK, wantLatest: 1},
		{name: "rotate", method: http.MethodPost, path: path + "/rotate", wantStatus: http.StatusOK, wantLatest: 2},
		{name: "show after rotate", method: http.MethodGet, path: path, wantStatus: http.StatusOK, wantLatest: 2},
		{name: "rotate unknown", method: http.MethodPost, path: "/admin/kms/keys/missing/rotate", wantStatus: http.StatusNotFound},
		{name: "sse rotate maps to the default key", method: http.MethodPost, path: "/admin/sse/keys/rotate", wantStatus: http.StatusOK, wantLatest: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := s.do(t, tt.method, tt.path, nil, "")
			if resp.StatusCode != tt.wantStatus {
				raw, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tt.wantStatus, raw)
			}
			if tt.wantLatest == 0 {
				resp.Body.Close()
				return
			}

			var out struct {
				LatestVersion int64 `json:"latest_version"`
			}
			decodeJSON(t, resp, &out)
			if out.LatestVersion != tt.wantLatest {
				t.Fatalf("latest_version=%d want %d", out.LatestVersion, tt.wantLatest)
			}
		})
	}
}

func TestAdminKMSRewrap(t *testing.T) {
	s := newTestServer(t)
	enableAdminMasterKey(t)

	ctx, cancel := context.WithCancel(context.Background())
	r, err := object.StartKMSRewrapper(ctx)
	if err != nil {
		t.Fatalf("start rewrapper: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		r.Wait()
	})

	resp := s.do(t, http.MethodPost, "/admin/kms/rewrap", strings.NewReader(`{"bucket":"missing-bucket"}`), "application/json")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown bucket status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = s.do(t, http.MethodPost, "/admin/kms/rewrap", nil, "")
	if resp.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("start status=%d body=%s", resp.StatusCode, raw)
	}
	resp.Body.Close()
	r.Wait()

	resp = s.do(t, http.MethodGet, "/admin/kms/rewrap", nil, "")
	var status object.RewrapStatus
	decodeJSON(t, resp, &status)
	if status.State != object.RewrapDone {
		t.Fatalf("status=%+v", status)
	}
}
