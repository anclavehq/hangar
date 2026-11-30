package client

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetStatusReturnsADegradedReport(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"degraded","version":"v1"}`))
	}))
	t.Cleanup(server.Close)

	c, err := New(Options{Server: server.URL})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	out, err := c.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	if out["status"] != "degraded" {
		t.Fatalf("status=%v want degraded", out["status"])
	}
}
