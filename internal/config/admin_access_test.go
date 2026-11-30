package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadServerConfigAdminAccess(t *testing.T) {
	strongToken := strings.Repeat("a", minAdminTokenLength)

	tests := []struct {
		name     string
		api      string
		envToken string
		wantErr  string
	}{
		{name: "default bind is loopback", api: ""},
		{name: "unauthenticated on loopback ipv4", api: "bind_addr = \"127.0.0.1:0\"\nallow_unauthenticated_admin = true\n"},
		{name: "unauthenticated on loopback ipv6", api: "bind_addr = \"[::1]:0\"\nallow_unauthenticated_admin = true\n"},
		{name: "unauthenticated on localhost", api: "bind_addr = \"localhost:0\"\nallow_unauthenticated_admin = true\n"},
		{name: "unauthenticated on all interfaces", api: "bind_addr = \":0\"\nallow_unauthenticated_admin = true\n", wantErr: "allow_unauthenticated_admin requires a loopback"},
		{name: "unauthenticated on a public address", api: "bind_addr = \"0.0.0.0:0\"\nallow_unauthenticated_admin = true\n", wantErr: "allow_unauthenticated_admin requires a loopback"},
		{name: "token makes any bind acceptable", api: fmt.Sprintf("bind_addr = \":0\"\nallow_unauthenticated_admin = true\nadmin_token = %q\n", strongToken)},
		{name: "short token refused", api: "admin_token = \"short\"\n", wantErr: "openssl rand -hex 32"},
		{name: "token one character short refused", api: fmt.Sprintf("admin_token = %q\n", strongToken[1:]), wantErr: "at least 32"},
		{name: "short env token refused", envToken: "short", wantErr: "at least 32"},
		{name: "strong env token accepted", envToken: strongToken},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)
			t.Setenv(adminTokenEnvVariable, tt.envToken)

			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			body := fmt.Sprintf("data_directory = %q\n\n[api]\n%s", dir, tt.api)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			err := LoadServerConfig(path)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("LoadServerConfig: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("LoadServerConfig: err=%v want substring %q", err, tt.wantErr)
			}
		})
	}
}
