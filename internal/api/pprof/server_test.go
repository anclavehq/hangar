package pprof

import (
	"net"
	"net/http"
	"testing"
)

func TestNewServerExposesProfilesOnLoopback(t *testing.T) {
	srv := NewServer()

	host, _, err := net.SplitHostPort(srv.Addr)
	if err != nil {
		t.Fatalf("split %q: %v", srv.Addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("pprof bind address %q is not loopback", srv.Addr)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		<-served
	})

	tests := []struct {
		name string
		path string
	}{
		{name: "index", path: "/debug/pprof/"},
		{name: "heap", path: "/debug/pprof/heap"},
		{name: "allocs", path: "/debug/pprof/allocs"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := http.Get("http://" + ln.Addr().String() + tc.path)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s status=%d want 200", tc.path, resp.StatusCode)
			}
		})
	}
}
