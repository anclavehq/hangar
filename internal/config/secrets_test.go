package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindSecretSkipsUnreadableDirectories(t *testing.T) {
	base := t.TempDir()
	broken := filepath.Join(base, "broken")
	if err := os.WriteFile(broken, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(base, "empty")
	holder := filepath.Join(base, "holder")
	if err := writeSecretFile(filepath.Join(holder, adminTokenFileName), "token"); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		dirs     []string
		wantPath string
		wantErr  bool
	}{
		{name: "copy found past an unreadable drive", dirs: []string{broken, holder}, wantPath: filepath.Join(holder, adminTokenFileName)},
		{name: "no copy and an unreadable drive", dirs: []string{broken, empty}, wantErr: true},
		{name: "no copy anywhere", dirs: []string{empty}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path, info, err := findSecret(tc.dirs, adminTokenFileName)
			if (err != nil) != tc.wantErr {
				t.Fatalf("findSecret error = %v, want error %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if path != tc.wantPath || (info != nil) != (tc.wantPath != "") {
				t.Fatalf("findSecret = %q, %v; want %q", path, info, tc.wantPath)
			}
		})
	}
}
