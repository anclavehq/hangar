package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"
)

func runConfig(t *testing.T, args ...string) (string, string, error) {
	t.Helper()

	var stdout, stderr bytes.Buffer
	app := &cli.App{
		Name:      "config",
		Commands:  Commands(),
		Writer:    &stdout,
		ErrWriter: &stderr,
	}
	err := app.Run(append([]string{"config"}, args...))
	return stdout.String(), stderr.String(), err
}

func listTree(t *testing.T, root string) []string {
	t.Helper()

	var paths []string
	err := filepath.Walk(root, func(path string, _ os.FileInfo, err error) error {
		paths = append(paths, path)
		return err
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return paths
}

func TestInitWritesPrivateTemplateThatChecksClean(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	path := filepath.Join(dir, "hangar.toml")

	if _, _, err := runConfig(t, "init", "--path", path); err != nil {
		t.Fatalf("init: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != configFileMode {
		t.Errorf("mode = %o, want %o", got, configFileMode)
	}

	stdout, stderr, err := runConfig(t, "check", "-c", path)
	if err != nil {
		t.Fatalf("check of the generated template: %v", err)
	}
	if !strings.Contains(stdout, "is valid") || stderr != "" {
		t.Errorf("check output stdout=%q stderr=%q", stdout, stderr)
	}
}

func TestInitRefusesToOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	_, _, err := runConfig(t, "init", "--path", path)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("init: err=%v want already exists", err)
	}

	got, err := os.ReadFile(path)
	if err != nil || string(got) != "keep me" {
		t.Errorf("existing file changed: %q (err=%v)", got, err)
	}
}

func TestCheckAndShowTouchNothing(t *testing.T) {
	token := strings.Repeat("k", 40)

	tests := []struct {
		name       string
		command    string
		body       string
		wantErr    string
		wantOut    []string
		notWantOut []string
	}{
		{name: "check valid", command: "check", body: "", wantOut: []string{"is valid"}},
		{name: "check typo", command: "check", body: "[api]\nbind_adr = \"127.0.0.1:8080\"\n", wantErr: `did you mean "api.bind_addr"?`},
		{name: "check bad value", command: "check", body: "[storage]\nchunk_size = 10\n", wantErr: "storage.chunk_size"},
		{name: "show redacts", command: "show", body: fmt.Sprintf("[api]\nadmin_token = %q\n", token), wantOut: []string{`admin_token = "<redacted>"`, "# file", "# default"}, notWantOut: []string{token}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HANGAR_ADMIN_TOKEN", "")
			t.Setenv("HANGAR_MASTER_KEY", "")

			root := t.TempDir()
			path := filepath.Join(root, "config.toml")
			body := fmt.Sprintf("data_directory = %q\n%s", filepath.Join(root, "data"), tt.body)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			before := listTree(t, root)

			stdout, _, err := runConfig(t, tt.command, "-c", path)
			if tt.wantErr == "" && err != nil {
				t.Fatalf("%s: %v", tt.command, err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("%s: err=%v want substring %q", tt.command, err, tt.wantErr)
			}
			for _, want := range tt.wantOut {
				if !strings.Contains(stdout, want) {
					t.Errorf("output misses %q:\n%s", want, stdout)
				}
			}
			for _, leak := range tt.notWantOut {
				if strings.Contains(stdout, leak) {
					t.Errorf("output contains %q:\n%s", leak, stdout)
				}
			}

			if after := listTree(t, root); fmt.Sprint(after) != fmt.Sprint(before) {
				t.Errorf("%s changed the directory: before=%v after=%v", tt.command, before, after)
			}
		})
	}
}
