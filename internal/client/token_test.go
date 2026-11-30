package client

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClientReadsAdminTokenFromEnv(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "admin-token")
	if err := os.WriteFile(tokenFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatalf("write token: %v", err)
	}

	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "secrets"), 0o700); err != nil {
		t.Fatalf("mkdir secrets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "secrets", "admin-token"), []byte("generated\n"), 0o600); err != nil {
		t.Fatalf("write generated token: %v", err)
	}

	tests := []struct {
		name     string
		token    string
		file     string
		dataDir  string
		wantAuth string
		wantErr  string
	}{
		{name: "token variable", token: "from-env", wantAuth: "Bearer from-env"},
		{name: "token file", file: tokenFile, wantAuth: "Bearer from-file"},
		{name: "token variable wins", token: "from-env", file: tokenFile, wantAuth: "Bearer from-env"},
		{name: "missing token file", file: filepath.Join(t.TempDir(), "absent"), wantErr: "HANGAR_ADMIN_TOKEN_FILE"},
		{name: "generated token in the data directory", dataDir: dataDir, wantAuth: "Bearer generated"},
		{name: "file env wins over the generated token", file: tokenFile, dataDir: dataDir, wantAuth: "Bearer from-file"},
		{name: "no token anywhere", dataDir: t.TempDir(), wantAuth: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HANGAR_ADMIN_TOKEN", tt.token)
			t.Setenv("HANGAR_ADMIN_TOKEN_FILE", tt.file)
			t.Setenv("HANGAR_DATA_DIRECTORY", tt.dataDir)
			t.Chdir(t.TempDir())

			var gotAuth string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)

			c, err := New(Options{Server: server.URL})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("New: err=%v want substring %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			resp, err := c.doRequest(http.MethodGet, "/", nil)
			if err != nil {
				t.Fatalf("doRequest: %v", err)
			}
			resp.Body.Close()

			if gotAuth != tt.wantAuth {
				t.Errorf("Authorization = %q, want %q", gotAuth, tt.wantAuth)
			}
		})
	}
}

func TestGeneratedTokenOnlyGoesToLoopbackServers(t *testing.T) {
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, "secrets"), 0o700); err != nil {
		t.Fatalf("mkdir secrets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "secrets", "admin-token"), []byte("generated\n"), 0o600); err != nil {
		t.Fatalf("write generated token: %v", err)
	}

	tests := []struct {
		server string
		want   string
	}{
		{server: "http://localhost:8080", want: "generated"},
		{server: "http://127.0.0.1:8080", want: "generated"},
		{server: "https://[::1]:8080", want: "generated"},
		{server: "https://hangar.example.com:8080", want: ""},
		{server: "http://10.0.0.2:8080", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.server, func(t *testing.T) {
			t.Setenv("HANGAR_ADMIN_TOKEN", "")
			t.Setenv("HANGAR_ADMIN_TOKEN_FILE", "")
			t.Setenv("HANGAR_DATA_DIRECTORY", dataDir)

			got, _, err := resolveAdminToken("", tt.server)
			if err != nil {
				t.Fatalf("resolveAdminToken: %v", err)
			}
			if got != tt.want {
				t.Errorf("token = %q, want %q", got, tt.want)
			}
		})
	}
}
