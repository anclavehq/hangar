package config

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/database"
)

func resetConfigForTest(t *testing.T) {
	t.Helper()

	mu.Lock()
	c = DefaultServerConfig()
	masterKey = nil
	adminToken = ""
	mu.Unlock()

	t.Setenv("HANGAR_MASTER_KEY", "")
	t.Setenv("HANGAR_ADMIN_TOKEN", "")
	t.Cleanup(func() { _ = database.Close() })
}

func TestLoadServerConfigKeepsFileOnDecodeError(t *testing.T) {
	resetConfigForTest(t)

	path := filepath.Join(t.TempDir(), "config.toml")
	body := []byte("data_directory = \"x\"\n[api\nadmin_token = \"secret\"\n")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if err := LoadServerConfig(path); err == nil {
		t.Fatalf("LoadServerConfig: want error for malformed config")
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(got) != string(body) {
		t.Fatalf("config file was modified: %q", got)
	}
}

func TestLoadServerConfigMissingFileWritesNoConfig(t *testing.T) {
	resetConfigForTest(t)

	tmp := t.TempDir()
	t.Chdir(tmp)

	path := filepath.Join(tmp, "config.toml")
	if err := LoadServerConfig(path); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing config file was written (stat err=%v)", err)
	}
}

func TestLoadServerConfigMinimalKeepsDefaults(t *testing.T) {
	resetConfigForTest(t)

	tmp := t.TempDir()
	path := filepath.Join(tmp, "config.toml")
	body := fmt.Sprintf("data_directory = %q\n\n[api]\nbind_addr = \":0\"\n", tmp)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if err := LoadServerConfig(path); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}

	mu.RLock()
	defer mu.RUnlock()

	if c.Storage.ChunkSize != 4194304 {
		t.Errorf("ChunkSize: got=%d want=4194304", c.Storage.ChunkSize)
	}
	if c.GC.Interval != Duration(24*time.Hour) {
		t.Errorf("GC interval: got=%s want=24h", c.GC.Interval)
	}
}

func TestLoadServerConfigMasterKey(t *testing.T) {
	valid := base64.StdEncoding.EncodeToString(make([]byte, 32))
	short := base64.StdEncoding.EncodeToString(make([]byte, 16))

	tests := []struct {
		name    string
		key     string
		wantErr string
	}{
		{name: "empty allowed", key: ""},
		{name: "valid", key: valid},
		{name: "bad base64", key: "!!!notbase64", wantErr: "not valid base64"},
		{name: "wrong length", key: short, wantErr: "must decode to 32 bytes"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resetConfigForTest(t)

			tmp := t.TempDir()
			path := filepath.Join(tmp, "config.toml")
			body := fmt.Sprintf("data_directory = %q\n\n[api]\nbind_addr = \":0\"\n\n[security]\nmaster_key_b64 = %q\n", tmp, tc.key)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			err := LoadServerConfig(path)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("LoadServerConfig: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("LoadServerConfig: err=%v want substring %q", err, tc.wantErr)
			}
		})
	}
}
