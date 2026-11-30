package config

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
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

func TestLoadKeepsTheOldDefaultsForAnExistingStore(t *testing.T) {
	tests := []struct {
		name          string
		existingStore bool
		extra         string
		env           map[string]string
		wantS3        bool
		wantLifecycle bool
		wantWarnings  []string
	}{
		{
			name:          "existing store without the keys keeps both off",
			existingStore: true,
			wantWarnings:  []string{"s3.enabled = true", "HANGAR_S3_ENABLED=true", "lifecycle.enabled = true", "HANGAR_LIFECYCLE_ENABLED=true"},
		},
		{
			name:          "existing store with the keys set in the file",
			existingStore: true,
			extra:         "\n[s3]\nenabled = true\n\n[lifecycle]\nenabled = true\n",
			wantS3:        true,
			wantLifecycle: true,
		},
		{
			name:          "existing store with the keys set in the environment",
			existingStore: true,
			env:           map[string]string{"HANGAR_S3_ENABLED": "true", "HANGAR_LIFECYCLE_ENABLED": "true"},
			wantS3:        true,
			wantLifecycle: true,
		},
		{
			name:          "new store gets the new defaults",
			wantS3:        true,
			wantLifecycle: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeConfigFile(t, dir, tt.extra)
			if tt.existingStore {
				if err := os.MkdirAll(filepath.Join(dir, storeDirName), 0o755); err != nil {
					t.Fatalf("create store dir: %v", err)
				}
			}
			for name, value := range tt.env {
				t.Setenv(name, value)
			}

			loaded, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if loaded.cfg.S3.Enabled != tt.wantS3 || loaded.cfg.Lifecycle.Enabled != tt.wantLifecycle {
				t.Fatalf("s3.enabled=%v lifecycle.enabled=%v want %v %v", loaded.cfg.S3.Enabled, loaded.cfg.Lifecycle.Enabled, tt.wantS3, tt.wantLifecycle)
			}

			warnings := strings.Join(loaded.Warnings, "\n")
			for _, want := range tt.wantWarnings {
				if !strings.Contains(warnings, want) {
					t.Errorf("warnings %q do not mention %q", warnings, want)
				}
			}
			if len(tt.wantWarnings) == 0 && len(loaded.Warnings) != 0 {
				t.Errorf("unexpected warnings: %q", loaded.Warnings)
			}
		})
	}
}
