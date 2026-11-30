package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
)

func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()

	tree := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		tree[path] = fmt.Sprintf("%s %d %d", info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return tree
}

func assertTreeUnchanged(t *testing.T, root string, before map[string]string) {
	t.Helper()

	after := snapshotTree(t, root)
	for path, state := range after {
		if before[path] != state {
			t.Errorf("%s changed or appeared: %s", path, state)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			t.Errorf("%s disappeared", path)
		}
	}
}

func restartForTest(t *testing.T) {
	t.Helper()

	if err := database.Close(); err != nil {
		t.Fatalf("database.Close: %v", err)
	}
	resetConfigForTest(t)
}

func readTrimmed(t *testing.T, path string) string {
	t.Helper()

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.TrimSpace(string(content))
}

func TestStartServerWithoutConfigFileUsesDefaults(t *testing.T) {
	resetConfigForTest(t)
	t.Chdir(t.TempDir())

	if err := StartServer("config.toml"); err != nil {
		t.Fatalf("StartServer: %v", err)
	}

	checks := []struct {
		name string
		got  any
		want any
	}{
		{name: "data directory", got: DataPath(), want: "data"},
		{name: "admin bind", got: ServerConfig().API.BindAddr, want: "127.0.0.1:8080"},
		{name: "s3 enabled", got: S3Enabled(), want: true},
		{name: "s3 bind", got: S3BindAddr(), want: ":9000"},
		{name: "lifecycle enabled", got: LifecycleEnabled(), want: true},
		{name: "lifecycle interval", got: LifecycleInterval(), want: 24 * time.Hour},
		{name: "gc interval", got: GCInterval(), want: 24 * time.Hour},
		{name: "scrub interval", got: ScrubInterval(), want: time.Duration(0)},
		{name: "sync writes", got: SyncWrites(), want: true},
		{name: "admin token generated", got: len(AdminToken()), want: 2 * generatedTokenSize},
		{name: "master key generated", got: len(MasterKey()), want: masterKeyBytes},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if check.got != check.want {
				t.Errorf("got %v, want %v", check.got, check.want)
			}
		})
	}

	if _, err := os.Stat("config.toml"); !os.IsNotExist(err) {
		t.Errorf("StartServer wrote a config file (stat err=%v)", err)
	}
}

func TestStartServerGeneratesSecretsOnceWithPrivateModes(t *testing.T) {
	resetConfigForTest(t)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "")

	if err := StartServer(path); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	token, key := AdminToken(), MasterKey()

	secretsDir := filepath.Join(dir, secretsDirName)
	modes := []struct {
		path string
		want fs.FileMode
	}{
		{path: secretsDir, want: secretsDirMode},
		{path: filepath.Join(secretsDir, adminTokenFileName), want: secretsFileMode},
		{path: filepath.Join(secretsDir, masterKeyFileName), want: secretsFileMode},
	}
	for _, m := range modes {
		info, err := os.Stat(m.path)
		if err != nil {
			t.Fatalf("stat %s: %v", m.path, err)
		}
		if got := info.Mode().Perm(); got != m.want {
			t.Errorf("%s mode = %o, want %o", m.path, got, m.want)
		}
	}

	if got := readTrimmed(t, filepath.Join(secretsDir, adminTokenFileName)); got != token {
		t.Errorf("stored admin token does not match the loaded one")
	}

	before := snapshotTree(t, secretsDir)
	restartForTest(t)

	if err := StartServer(path); err != nil {
		t.Fatalf("StartServer restart: %v", err)
	}
	if AdminToken() != token {
		t.Errorf("admin token changed across restarts")
	}
	if !bytes.Equal(MasterKey(), key) {
		t.Errorf("master key changed across restarts")
	}
	assertTreeUnchanged(t, secretsDir, before)
}

func TestStartServerProvidedSecretsWin(t *testing.T) {
	token := strings.Repeat("t", minAdminTokenLength)
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, masterKeyBytes))

	tests := []struct {
		name          string
		extra         string
		env           map[string]string
		tokenFile     string
		wantToken     string
		wantKey       string
		wantGenerated []string
	}{
		{name: "token in file", extra: fmt.Sprintf("admin_token = %q\n", token), wantToken: token, wantGenerated: []string{masterKeyFileName}},
		{name: "token in env", env: map[string]string{"HANGAR_ADMIN_TOKEN": token}, wantToken: token, wantGenerated: []string{masterKeyFileName}},
		{name: "token in generic env", env: map[string]string{"HANGAR_API_ADMIN_TOKEN": token}, wantToken: token, wantGenerated: []string{masterKeyFileName}},
		{name: "token from file env", tokenFile: token, wantToken: token, wantGenerated: []string{masterKeyFileName}},
		{name: "master key in env", env: map[string]string{"HANGAR_MASTER_KEY": key}, wantKey: key, wantGenerated: []string{adminTokenFileName}},
		{name: "both provided", extra: fmt.Sprintf("admin_token = %q\n", token), env: map[string]string{"HANGAR_SECURITY_MASTER_KEY": key}, wantToken: token, wantKey: key},
		{name: "unauthenticated admin opt-in", extra: "bind_addr = \"127.0.0.1:0\"\nallow_unauthenticated_admin = true\n", wantGenerated: []string{masterKeyFileName}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)
			for name, value := range tt.env {
				t.Setenv(name, value)
			}
			if tt.tokenFile != "" {
				secretPath := filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(secretPath, []byte(tt.tokenFile+"\n"), 0o600); err != nil {
					t.Fatalf("write token file: %v", err)
				}
				t.Setenv("HANGAR_ADMIN_TOKEN_FILE", secretPath)
			}

			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			body := fmt.Sprintf("data_directory = %q\n\n[api]\n%s", dir, tt.extra)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			if err := StartServer(path); err != nil {
				t.Fatalf("StartServer: %v", err)
			}

			if tt.wantToken != "" && AdminToken() != tt.wantToken {
				t.Errorf("AdminToken = %q, want the provided token", AdminToken())
			}
			if tt.wantKey != "" && base64.StdEncoding.EncodeToString(MasterKey()) != tt.wantKey {
				t.Errorf("MasterKey is not the provided key")
			}

			entries, err := os.ReadDir(filepath.Join(dir, secretsDirName))
			if err != nil && !os.IsNotExist(err) {
				t.Fatalf("read secrets dir: %v", err)
			}
			var generated []string
			for _, e := range entries {
				generated = append(generated, e.Name())
			}
			if fmt.Sprint(generated) != fmt.Sprint(tt.wantGenerated) {
				t.Errorf("generated secrets = %v, want %v", generated, tt.wantGenerated)
			}
		})
	}
}

func TestStartServerClusterDoesNotGenerateMasterKey(t *testing.T) {
	resetConfigForTest(t)
	secret := base64.StdEncoding.EncodeToString(make([]byte, clusterSecretBytes))
	dir := t.TempDir()
	path := writeConfigFile(t, dir, fmt.Sprintf("\n[cluster]\nenabled = true\nnode_id = \"n1\"\nbind_addr = \"127.0.0.1:0\"\nshared_secret_b64 = %q\n", secret))

	if err := StartServer(path); err != nil {
		t.Fatalf("StartServer: %v", err)
	}

	if MasterKey() != nil {
		t.Errorf("cluster node generated its own master key")
	}
	if _, err := os.Stat(filepath.Join(dir, secretsDirName, masterKeyFileName)); !os.IsNotExist(err) {
		t.Errorf("master-key file written in cluster mode (stat err=%v)", err)
	}
}

func TestLoadServerConfigDoesNotGenerateSecrets(t *testing.T) {
	resetConfigForTest(t)
	dir := t.TempDir()

	if err := LoadServerConfig(writeConfigFile(t, dir, "")); err != nil {
		t.Fatalf("LoadServerConfig: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, secretsDirName)); !os.IsNotExist(err) {
		t.Errorf("LoadServerConfig created the secrets directory (stat err=%v)", err)
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	sharedSecret := base64.StdEncoding.EncodeToString(make([]byte, clusterSecretBytes))
	secretFile := filepath.Join(t.TempDir(), "shared")
	if err := os.WriteFile(secretFile, []byte(sharedSecret+"\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	tests := []struct {
		name       string
		env        map[string]string
		path       string
		wantSource string
		check      func(cfg *serverConfig) bool
	}{
		{name: "nested string", env: map[string]string{"HANGAR_KMS_VAULT_ENDPOINT": "https://vault:8200"}, path: "kms.vault.endpoint",
			check: func(cfg *serverConfig) bool { return cfg.KMS.Vault.Endpoint == "https://vault:8200" }},
		{name: "list", env: map[string]string{"HANGAR_CLUSTER_SEEDS": "10.0.0.1:7000, 10.0.0.2:7000,"}, path: "cluster.seeds",
			check: func(cfg *serverConfig) bool {
				return fmt.Sprint(cfg.Cluster.Seeds) == "[10.0.0.1:7000 10.0.0.2:7000]"
			}},
		{name: "duration", env: map[string]string{"HANGAR_GC_INTERVAL": "90m"}, path: "gc.interval",
			check: func(cfg *serverConfig) bool { return cfg.GC.Interval == Duration(90*time.Minute) }},
		{name: "bool", env: map[string]string{"HANGAR_S3_ENABLED": "false"}, path: "s3.enabled",
			check: func(cfg *serverConfig) bool { return !cfg.S3.Enabled }},
		{name: "int", env: map[string]string{"HANGAR_STORAGE_MIN_FREE_PCT": "10"}, path: "storage.min_free_pct",
			check: func(cfg *serverConfig) bool { return cfg.Storage.MinFreePct == 10 }},
		{name: "top level", env: map[string]string{"HANGAR_DATA_DIRECTORY": "/srv/hangar"}, path: "data_directory",
			check: func(cfg *serverConfig) bool { return cfg.DataDirectory == "/srv/hangar" }},
		{name: "legacy master key alias", env: map[string]string{"HANGAR_MASTER_KEY": "abc"}, path: "security.master_key",
			check: func(cfg *serverConfig) bool { return cfg.Security.MasterKey == "abc" }},
		{name: "secret from file", env: map[string]string{"HANGAR_CLUSTER_SHARED_SECRET_B64_FILE": secretFile}, path: "cluster.shared_secret_b64",
			check: func(cfg *serverConfig) bool { return cfg.Cluster.SharedSecretB64 == sharedSecret }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)
			var name string
			for k, v := range tt.env {
				t.Setenv(k, v)
				name = k
			}

			loaded, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !tt.check(loaded.cfg) {
				t.Errorf("%s not applied", name)
			}
			if got := loaded.source(tt.path); got != "env "+name {
				t.Errorf("source(%s) = %q, want %q", tt.path, got, "env "+name)
			}
		})
	}
}

func TestLoadEnvErrors(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{name: "bad bool", env: map[string]string{"HANGAR_S3_ENABLED": "maybe"}, wantErr: `HANGAR_S3_ENABLED (s3.enabled): "maybe" is not a boolean`},
		{name: "bad duration", env: map[string]string{"HANGAR_LIFECYCLE_INTERVAL": "24"}, wantErr: `HANGAR_LIFECYCLE_INTERVAL (lifecycle.interval): "24" is not a duration`},
		{name: "bad int", env: map[string]string{"HANGAR_STORAGE_CHUNK_SIZE": "4MB"}, wantErr: `HANGAR_STORAGE_CHUNK_SIZE (storage.chunk_size): "4MB" is not an integer`},
		{name: "alias and generic both set", env: map[string]string{"HANGAR_ADMIN_TOKEN": "a", "HANGAR_API_ADMIN_TOKEN": "b"}, wantErr: "set only one"},
		{name: "value and file both set", env: map[string]string{"HANGAR_MASTER_KEY": "a", "HANGAR_MASTER_KEY_FILE": "/x"}, wantErr: "set only one"},
		{name: "missing secret file", env: map[string]string{"HANGAR_ADMIN_TOKEN_FILE": "/nonexistent/token"}, wantErr: "HANGAR_ADMIN_TOKEN_FILE: read /nonexistent/token"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}

			_, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load: err=%v want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadEnvOverridingFileWarns(t *testing.T) {
	resetConfigForTest(t)
	t.Setenv("HANGAR_S3_REGION", "eu-west-3")

	loaded, err := Load(writeConfigFile(t, t.TempDir(), "\n[s3]\nregion = \"us-east-2\"\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	if loaded.cfg.S3.Region != "eu-west-3" {
		t.Errorf("region = %q, want the env value", loaded.cfg.S3.Region)
	}
	if !strings.Contains(strings.Join(loaded.Warnings, "\n"), "HANGAR_S3_REGION overrides s3.region") {
		t.Errorf("warnings = %v, want an override warning", loaded.Warnings)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	tests := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{name: "misspelled key", extra: "admin_tokn = \"x\"\n", wantErr: `unknown key "api.admin_tokn" (did you mean "api.admin_token"?)`},
		{name: "misspelled section", extra: "\n[s4]\nenabled = true\n", wantErr: `unknown key "s4" (did you mean "s3"?)`},
		{name: "truncated key", extra: "\n[storage]\nchunk = 1024\n", wantErr: `unknown key "storage.chunk" (did you mean "storage.chunk_size"?)`},
		{name: "webhook field", extra: "\n[[notify.webhook]]\nid = \"a\"\nendpiont = \"http://x/\"\n", wantErr: `unknown key "notify.webhook.endpiont" (did you mean "notify.webhook.endpoint"?)`},
		{name: "no close match", extra: "\n[storage]\nwibble_wobble = 1\n", wantErr: `unknown key "storage.wibble_wobble"`},
		{name: "wrong type names the key", extra: "allow_unauthenticated_admin = \"yes\"\n", wantErr: "api.allow_unauthenticated_admin"},
		{name: "old and new name together", extra: "\n[gc]\ninterval = \"1h\"\n\n[garbage_collection]\ninterval_hours = 2\n", wantErr: "sets both gc.interval and its deprecated name garbage_collection.interval_hours"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			_, err := Load(writeConfigFile(t, t.TempDir(), tt.extra))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load: err=%v want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadMapsDeprecatedKeys(t *testing.T) {
	tests := []struct {
		name  string
		extra string
		old   string
		path  string
		check func(cfg *serverConfig) bool
	}{
		{name: "gc interval hours", extra: "\n[garbage_collection]\ninterval_hours = 6\n", old: "garbage_collection.interval_hours", path: "gc.interval",
			check: func(cfg *serverConfig) bool { return cfg.GC.Interval == Duration(6*time.Hour) }},
		{name: "scrub interval hours", extra: "\n[scrub]\ninterval_hours = 12\n", old: "scrub.interval_hours", path: "scrub.interval",
			check: func(cfg *serverConfig) bool { return cfg.Scrub.Interval == Duration(12*time.Hour) }},
		{name: "lifecycle interval hours", extra: "\n[lifecycle]\ninterval_hours = 2\n", old: "lifecycle.interval_hours", path: "lifecycle.interval",
			check: func(cfg *serverConfig) bool { return cfg.Lifecycle.Interval == Duration(2*time.Hour) }},
		{name: "lifecycle interval hours zero keeps the default", extra: "\n[lifecycle]\ninterval_hours = 0\n", old: "lifecycle.interval_hours", path: "lifecycle.interval",
			check: func(cfg *serverConfig) bool { return cfg.Lifecycle.Interval == Duration(24*time.Hour) }},
		{name: "scrub interval hours zero keeps the scrub off", extra: "\n[scrub]\ninterval_hours = 0\n", old: "scrub.interval_hours", path: "scrub.interval",
			check: func(cfg *serverConfig) bool { return cfg.Scrub.Interval == 0 }},
		{name: "rate limit window seconds", extra: "\n[rate_limit]\nwindow_sec = 30\n", old: "rate_limit.window_sec", path: "rate_limit.window",
			check: func(cfg *serverConfig) bool { return cfg.RateLimit.Window == Duration(30*time.Second) }},
		{name: "master key b64", extra: "\n[security]\nmaster_key_b64 = \"abc\"\n", old: "security.master_key_b64", path: "security.master_key",
			check: func(cfg *serverConfig) bool { return cfg.Security.MasterKey == "abc" }},
		{name: "cluster listen", extra: "\n[cluster]\nlisten = \":7000\"\n", old: "cluster.listen", path: "cluster.bind_addr",
			check: func(cfg *serverConfig) bool { return cfg.Cluster.BindAddr == ":7000" }},
		{name: "cluster heartbeat ms", extra: "\n[cluster]\nheartbeat_ms = 250\n", old: "cluster.heartbeat_ms", path: "cluster.heartbeat",
			check: func(cfg *serverConfig) bool { return cfg.Cluster.Heartbeat == Duration(250*time.Millisecond) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			loaded, err := Load(writeConfigFile(t, t.TempDir(), tt.extra))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if !tt.check(loaded.cfg) {
				t.Errorf("%s not mapped to %s", tt.old, tt.path)
			}
			if got, want := loaded.source(tt.path), "file (deprecated "+tt.old+")"; got != want {
				t.Errorf("source = %q, want %q", got, want)
			}
			if want := tt.old + " is deprecated"; !strings.Contains(strings.Join(loaded.Warnings, "\n"), want) {
				t.Errorf("warnings = %v, want %q", loaded.Warnings, want)
			}
		})
	}
}

func TestEnvNamesAreUnique(t *testing.T) {
	seen := map[string]string{}
	for _, f := range configFields {
		if !f.envSettable() {
			continue
		}
		for _, name := range fieldEnvNames(f) {
			if other, ok := seen[name]; ok {
				t.Errorf("%s maps to both %s and %s", name, other, f.path)
			}
			seen[name] = f.path
		}
	}
}

func TestOfflineLoadersLeaveDirectoryUntouched(t *testing.T) {
	tests := []struct {
		name    string
		load    func(path string) error
		wantErr string
	}{
		{name: "check", load: func(path string) error { _, err := Check(path); return err }},
		{name: "open existing", load: OpenExisting, wantErr: "no Hangar database"},
		{name: "api listener", load: func(path string) error { _, err := ReadAPIListener(path); return err }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetConfigForTest(t)

			root := t.TempDir()
			path := filepath.Join(root, "config.toml")
			body := fmt.Sprintf("data_directory = %q\n", filepath.Join(root, "data"))
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}
			before := snapshotTree(t, root)

			err := tt.load(path)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("load: %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("load: err=%v want substring %q", err, tt.wantErr)
			}

			assertTreeUnchanged(t, root, before)
		})
	}
}

func TestOpenExistingOpensServerData(t *testing.T) {
	resetConfigForTest(t)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "")

	if err := StartServer(path); err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	token := AdminToken()
	restartForTest(t)

	if err := OpenExisting(path); err != nil {
		t.Fatalf("OpenExisting: %v", err)
	}
	if AdminToken() != token {
		t.Errorf("OpenExisting did not read the stored admin token")
	}
}

func TestStartServerRefusesNestedLegacyDataLayout(t *testing.T) {
	resetConfigForTest(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data", storeDirName), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	err := StartServer(writeConfigFile(t, dir, ""))
	if err == nil || !strings.Contains(err.Error(), "holds no database but") {
		t.Fatalf("StartServer: err=%v want the nested layout error", err)
	}

	for _, name := range []string{storeDirName, secretsDirName} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("StartServer created %s next to the existing data (stat err=%v)", name, err)
		}
	}
}

func TestRenderRedactsSecretsAndNamesSources(t *testing.T) {
	resetConfigForTest(t)
	token := strings.Repeat("s", minAdminTokenLength)
	hookToken := "hook-secret-value"
	t.Setenv("HANGAR_S3_REGION", "eu-west-3")

	loaded, err := Load(writeConfigFile(t, t.TempDir(), fmt.Sprintf("admin_token = %q\n\n[[notify.webhook]]\nid = \"a\"\nendpoint = \"http://x/\"\nauth_token = %q\n", token, hookToken)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	var out bytes.Buffer
	if err := loaded.Render(&out); err != nil {
		t.Fatalf("Render: %v", err)
	}
	text := out.String()

	for _, secret := range []string{token, hookToken} {
		if strings.Contains(text, secret) {
			t.Errorf("rendered config leaks a secret:\n%s", text)
		}
	}

	wants := []string{
		`admin_token = "<redacted>"`,
		"# file",
		`region = "eu-west-3"`,
		"# env HANGAR_S3_REGION",
		`interval = "24h"`,
		`master_key = ""`,
		"generated on first start into",
		"# default",
		"[kms.vault]",
		"[[notify.webhook]]",
	}
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("rendered config misses %q:\n%s", want, text)
		}
	}
}

func TestDurationStringIsShort(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want string
	}{
		{in: 24 * time.Hour, want: "24h"},
		{in: 90 * time.Minute, want: "1h30m"},
		{in: time.Minute, want: "1m"},
		{in: 90 * time.Second, want: "1m30s"},
		{in: 500 * time.Millisecond, want: "500ms"},
		{in: 0, want: "0s"},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			if got := Duration(tt.in).String(); got != tt.want {
				t.Errorf("Duration(%s).String() = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStartServerNeverGeneratesAMasterKeyForAnExistingStore(t *testing.T) {
	resetConfigForTest(t)
	dir := t.TempDir()
	path := writeConfigFile(t, dir, "")
	if err := os.MkdirAll(filepath.Join(dir, storeDirName), 0o755); err != nil {
		t.Fatalf("create store dir: %v", err)
	}

	if err := StartServer(path); err != nil {
		t.Fatalf("StartServer: %v", err)
	}

	if MasterKey() != nil {
		t.Errorf("a master key was generated for a store that already holds data")
	}
	if _, err := os.Stat(filepath.Join(dir, secretsDirName, masterKeyFileName)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("master key file written for an existing store (stat err=%v)", err)
	}
	if AdminToken() == "" {
		t.Errorf("admin token not generated")
	}
}
