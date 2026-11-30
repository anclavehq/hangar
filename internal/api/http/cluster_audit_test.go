package http

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/cluster"
	"github.com/anclavehq/hangar/internal/service/audit"
)

func TestClusterMutationsAreAudited(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		body       string
		wantAction string
		wantTarget string
		wantResult string
	}{
		{name: "layout apply", method: http.MethodPut, path: "/admin/cluster/layout", body: `{"version":2,"nodes":[{"id":"self","addr":"127.0.0.1:1"},{"id":"peer","addr":"127.0.0.1:2"}]}`, wantAction: "cluster.layout.apply", wantTarget: "2", wantResult: audit.ResultSuccess},
		{name: "stale layout apply", method: http.MethodPut, path: "/admin/cluster/layout", body: `{"version":1,"nodes":[{"id":"self","addr":"127.0.0.1:1"}]}`, wantAction: "cluster.layout.apply", wantTarget: "1", wantResult: audit.ResultError},
		{name: "node drain", method: http.MethodPost, path: "/admin/cluster/node/peer/drain", wantAction: "cluster.node.drain", wantTarget: "peer", wantResult: audit.ResultSuccess},
		{name: "node remove", method: http.MethodDelete, path: "/admin/cluster/node/peer", wantAction: "cluster.node.remove", wantTarget: "peer", wantResult: audit.ResultSuccess},
		{name: "unknown node remove", method: http.MethodDelete, path: "/admin/cluster/node/ghost", wantAction: "cluster.node.remove", wantTarget: "ghost", wantResult: audit.ResultError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServer(t)
			if err := audit.Init(audit.Options{Enabled: true, Path: filepath.Join(t.TempDir(), "audit.jsonl")}); err != nil {
				t.Fatalf("audit init: %v", err)
			}
			t.Cleanup(func() { _ = audit.Close() })

			cl := cluster.New(cluster.Config{NodeID: "self", Listen: "127.0.0.1:1", Secret: []byte("k"), HeartbeatMS: 100})
			cluster.SetGlobal(cl)
			t.Cleanup(func() { cluster.SetGlobal(nil) })

			seed := &cluster.Layout{Version: 1, Nodes: []cluster.LayoutNode{{ID: "self", Addr: "127.0.0.1:1"}, {ID: "peer", Addr: "127.0.0.1:2"}}}
			if err := cl.ApplyLayout(seed); err != nil {
				t.Fatalf("seed layout: %v", err)
			}

			resp := s.do(t, tt.method, tt.path, strings.NewReader(tt.body), "application/json")
			resp.Body.Close()

			events, err := audit.Tail(10)
			if err != nil {
				t.Fatalf("audit tail: %v", err)
			}
			if len(events) == 0 {
				t.Fatalf("no audit event recorded (status %d)", resp.StatusCode)
			}

			last := events[len(events)-1]
			if last.Action != tt.wantAction || last.Target != tt.wantTarget || last.Result != tt.wantResult {
				t.Fatalf("event=%+v want action %s target %s result %s", last, tt.wantAction, tt.wantTarget, tt.wantResult)
			}
		})
	}
}
