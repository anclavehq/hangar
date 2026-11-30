package healthcheck

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sowahq/hangar/internal/config"
	"github.com/urfave/cli/v2"
)

func TestHealthURL(t *testing.T) {
	tests := []struct {
		name     string
		listener config.APIListener
		want     string
		wantErr  bool
	}{
		{name: "any host", listener: config.APIListener{BindAddr: ":8080"}, want: "http://127.0.0.1:8080/healthz"},
		{name: "ipv4 wildcard", listener: config.APIListener{BindAddr: "0.0.0.0:8080"}, want: "http://127.0.0.1:8080/healthz"},
		{name: "ipv6 wildcard", listener: config.APIListener{BindAddr: "[::]:8080"}, want: "http://[::1]:8080/healthz"},
		{name: "explicit host", listener: config.APIListener{BindAddr: "10.0.0.5:9090"}, want: "http://10.0.0.5:9090/healthz"},
		{name: "tls", listener: config.APIListener{BindAddr: ":8443", TLSEnabled: true}, want: "https://127.0.0.1:8443/healthz"},
		{name: "missing port", listener: config.APIListener{BindAddr: "localhost"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := healthURL(tt.listener)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("healthURL(%+v) = %q, want error", tt.listener, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("healthURL(%+v): %v", tt.listener, err)
			}
			if got != tt.want {
				t.Errorf("healthURL(%+v) = %q, want %q", tt.listener, got, tt.want)
			}
		})
	}
}

func TestProbe(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL + "/healthz"
	closed.Close()

	tests := []struct {
		name    string
		status  int
		url     string
		wantErr string
	}{
		{name: "healthy", status: http.StatusOK},
		{name: "unhealthy status", status: http.StatusServiceUnavailable, wantErr: "unexpected status 503"},
		{name: "listener down", url: closedURL, wantErr: "probe "},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url := tt.url
			if url == "" {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/healthz" {
						t.Errorf("probed path %q, want /healthz", r.URL.Path)
					}
					w.WriteHeader(tt.status)
				}))
				t.Cleanup(srv.Close)
				url = srv.URL + "/healthz"
			}

			err := probe(context.Background(), probeClient(), url)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("probe: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("probe: err=%v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestProbeTLSSelfSigned(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)

	if err := probe(context.Background(), probeClient(), srv.URL+"/healthz"); err != nil {
		t.Fatalf("probe over self-signed TLS: %v", err)
	}
}

func TestReadAPIListener(t *testing.T) {
	tests := []struct {
		name    string
		body    *string
		want    config.APIListener
		wantErr bool
	}{
		{name: "missing file keeps defaults", want: config.APIListener{BindAddr: "127.0.0.1:8080"}},
		{name: "custom bind", body: ptr("[api]\nbind_addr = \"0.0.0.0:9999\"\n"), want: config.APIListener{BindAddr: "0.0.0.0:9999"}},
		{name: "tls configured", body: ptr("[tls]\ncert_file = \"c.pem\"\nkey_file = \"k.pem\"\n"), want: config.APIListener{BindAddr: "127.0.0.1:8080", TLSEnabled: true}},
		{name: "tls half configured", body: ptr("[tls]\ncert_file = \"c.pem\"\n"), want: config.APIListener{BindAddr: "127.0.0.1:8080"}},
		{name: "malformed", body: ptr("[api\n"), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if tt.body != nil {
				if err := os.WriteFile(path, []byte(*tt.body), 0o600); err != nil {
					t.Fatalf("write config: %v", err)
				}
			}

			got, err := config.ReadAPIListener(path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ReadAPIListener = %+v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReadAPIListener: %v", err)
			}
			if got != tt.want {
				t.Errorf("ReadAPIListener = %+v, want %+v", got, tt.want)
			}
			if _, err := os.Stat(path); tt.body == nil && !os.IsNotExist(err) {
				t.Errorf("ReadAPIListener created %s (stat err=%v)", path, err)
			}
		})
	}
}

func TestRunHealthcheckAgainstLiveListener(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)

	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatalf("split listener addr: %v", err)
	}

	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[api]\nbind_addr = \":"+port+"\"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	app := &cli.App{Commands: []*cli.Command{Command()}}
	if err := app.Run([]string{"hangar", "healthcheck", "-c", path}); err != nil {
		t.Fatalf("healthcheck: %v", err)
	}
}

func ptr(s string) *string {
	return &s
}
