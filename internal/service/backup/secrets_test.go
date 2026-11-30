package backup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupCarriesGeneratedSecrets(t *testing.T) {
	tests := []struct {
		name        string
		withSecrets bool
	}{
		{name: "secrets directory present", withSecrets: true},
		{name: "no secrets directory", withSecrets: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := seedSourceDataDir(t, map[string][]byte{"k": []byte("v")}, nil)
			if tt.withSecrets {
				if err := os.Mkdir(filepath.Join(src, secretsDir), secretsDirMode); err != nil {
					t.Fatalf("mkdir secrets: %v", err)
				}
				if err := os.WriteFile(filepath.Join(src, secretsDir, "master-key"), []byte("key\n"), 0o600); err != nil {
					t.Fatalf("write secret: %v", err)
				}
			}

			out := filepath.Join(t.TempDir(), "backup")
			if _, err := Create(Layout{DataDir: src}, out); err != nil {
				t.Fatalf("Create: %v", err)
			}
			restored := filepath.Join(t.TempDir(), "restored")
			if _, err := Restore(out, Layout{DataDir: restored}); err != nil {
				t.Fatalf("Restore: %v", err)
			}

			for _, root := range []string{out, restored} {
				dir := filepath.Join(root, secretsDir)
				info, err := os.Stat(dir)
				if !tt.withSecrets {
					if !os.IsNotExist(err) {
						t.Errorf("%s exists without source secrets (err=%v)", dir, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("stat %s: %v", dir, err)
				}
				if got := info.Mode().Perm(); got != secretsDirMode {
					t.Errorf("%s mode = %o, want %o", dir, got, secretsDirMode)
				}

				key := filepath.Join(dir, "master-key")
				keyInfo, err := os.Stat(key)
				if err != nil {
					t.Fatalf("stat %s: %v", key, err)
				}
				if got := keyInfo.Mode().Perm(); got != 0o600 {
					t.Errorf("%s mode = %o, want 600", key, got)
				}
			}
		})
	}
}

func TestRestoreKeepsExistingSecrets(t *testing.T) {
	src := seedSourceDataDir(t, map[string][]byte{"k": []byte("v")}, nil)
	writeChunks(t, src, map[string][]byte{"secrets/admin-token": []byte("backed-up\n")})

	out := filepath.Join(t.TempDir(), "backup")
	if _, err := Create(Layout{DataDir: src}, out); err != nil {
		t.Fatalf("Create: %v", err)
	}

	target := t.TempDir()
	writeChunks(t, target, map[string][]byte{"secrets/admin-token": []byte("in-use\n")})

	if _, err := Restore(out, Layout{DataDir: target}); !errors.Is(err, ErrRestoreOccupied) {
		t.Fatalf("Restore over existing secrets: %v, want ErrRestoreOccupied", err)
	}
	got, err := os.ReadFile(filepath.Join(target, "secrets", "admin-token"))
	if err != nil || string(got) != "in-use\n" {
		t.Fatalf("existing secret after the refused restore: %q, %v", got, err)
	}
}
