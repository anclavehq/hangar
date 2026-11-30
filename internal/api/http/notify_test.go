package http

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/notify"
)

func TestNotifyStatus(t *testing.T) {
	tests := []struct {
		name     string
		webhooks []config.NotifyWebhook
		wantIDs  []string
	}{
		{name: "no notifier installed"},
		{name: "one webhook", webhooks: []config.NotifyWebhook{{ID: "audit", Endpoint: "http://127.0.0.1:1/", AuthToken: "secret"}}, wantIDs: []string{"audit"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)

			if tt.webhooks != nil {
				outbox, err := events.Open(database.LocalStore())
				if err != nil {
					t.Fatalf("events.Open: %v", err)
				}
				svc, err := notify.New(outbox, notify.Config{Webhooks: tt.webhooks, Concurrency: 1})
				if err != nil {
					t.Fatalf("notify.New: %v", err)
				}
				notify.Install(svc)
				t.Cleanup(func() { notify.Install(nil) })
			}

			resp := s.do(t, http.MethodGet, "/admin/notify/status", nil, "")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d", resp.StatusCode)
			}
			body := readBody(t, resp)

			var out struct {
				Targets []map[string]any `json:"targets"`
			}
			if err := json.Unmarshal(body, &out); err != nil {
				t.Fatalf("decode: %v body=%s", err, body)
			}
			if len(out.Targets) != len(tt.wantIDs) {
				t.Fatalf("targets=%v want ids %v", out.Targets, tt.wantIDs)
			}
			for i, target := range out.Targets {
				if target["id"] != tt.wantIDs[i] {
					t.Errorf("target %d id=%v want %s", i, target["id"], tt.wantIDs[i])
				}
				for _, field := range []string{"backlog", "oldest_pending_seconds", "delivered", "dropped"} {
					if _, ok := target[field]; !ok {
						t.Errorf("target %d missing %s", i, field)
					}
				}
				if _, leaked := target["auth_token"]; leaked {
					t.Errorf("status leaks the auth token")
				}
			}
		})
	}
}
