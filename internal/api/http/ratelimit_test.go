package http

import (
	"net/http"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestRateLimitBurst(t *testing.T) {
	testutil.SetupServer(t)
	config.SetRateLimitForTest(true, 3, time.Minute)
	t.Cleanup(func() { config.SetRateLimitForTest(false, 100, time.Minute) })

	s := serveTestRouter(t)

	var got429 bool
	for i := 0; i < 10; i++ {
		resp := s.do(t, http.MethodGet, "/status", nil, "")
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			got429 = true
			break
		}
	}
	if !got429 {
		t.Fatalf("expected at least one 429 within burst")
	}
}
