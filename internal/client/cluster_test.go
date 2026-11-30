package client

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestApplyClusterLayoutSendsAdminTokenAndBody(t *testing.T) {
	const token = "admin-secret"
	const layout = `{"version":2,"nodes":[]}`

	var gotAuth, gotBody, gotContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		gotBody = string(body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":2}`))
	}))
	t.Cleanup(server.Close)

	t.Setenv("HANGAR_ADMIN_TOKEN", token)
	if _, err := newTestClient(t, server.URL).ApplyClusterLayout([]byte(layout)); err != nil {
		t.Fatalf("ApplyClusterLayout: %v", err)
	}

	if gotAuth != "Bearer "+token {
		t.Errorf("Authorization=%q want %q", gotAuth, "Bearer "+token)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type=%q want application/json", gotContentType)
	}
	if gotBody != layout {
		t.Errorf("body=%q want %q", gotBody, layout)
	}
}
