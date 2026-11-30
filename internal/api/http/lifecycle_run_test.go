package http

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/lifecycle"
)

func TestLifecycleRunIsStartedInTheBackground(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "sweep")

	ctx, cancel := context.WithCancel(context.Background())
	runner := lifecycle.StartRunner(ctx)
	t.Cleanup(func() {
		cancel()
		runner.Wait()
	})

	resp := s.do(t, http.MethodPost, "/admin/lifecycle/run", nil, "")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("start status=%d want 202 body=%s", resp.StatusCode, readBody(t, resp))
	}
	var started lifecycle.RunStatus
	if err := json.Unmarshal(readBody(t, resp), &started); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	if started.State != lifecycle.RunRunning || started.StartedAt == nil {
		t.Fatalf("start answered %+v, want a running sweep", started)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		resp := s.do(t, http.MethodGet, "/admin/lifecycle/run", nil, "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status code=%d want 200", resp.StatusCode)
		}
		var status lifecycle.RunStatus
		if err := json.Unmarshal(readBody(t, resp), &status); err != nil {
			t.Fatalf("decode status: %v", err)
		}

		if status.State == lifecycle.RunSucceeded {
			if status.FinishedAt == nil {
				t.Fatalf("finished sweep has no finish time: %+v", status)
			}
			return
		}
		if status.State != lifecycle.RunRunning || time.Now().After(deadline) {
			t.Fatalf("sweep status=%+v, want it to succeed", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
