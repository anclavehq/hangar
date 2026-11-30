package backup

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func assertNoSharedFiles(t *testing.T, a, b string) {
	t.Helper()

	err := filepath.WalkDir(a, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}

		rel, err := filepath.Rel(a, path)
		if err != nil {
			return err
		}

		other, err := os.Stat(filepath.Join(b, rel))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}

		info, err := os.Stat(path)
		if err != nil {
			return err
		}

		if os.SameFile(info, other) {
			t.Errorf("%s is shared between %s and %s", rel, a, b)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", a, err)
	}
}

func TestBackupFilesAreIndependentCopies(t *testing.T) {
	kv := map[string][]byte{"bucket:alpha": []byte(`{"name":"alpha"}`), "metadata:alpha/k": []byte(`{}`)}
	chunks := map[string][]byte{"ab/cd/abcdef": bytes.Repeat([]byte{0xAB}, 4096)}

	tests := []struct {
		name  string
		pairs func(src, backupDir, restored string) [][2]string
	}{
		{name: "backup does not share files with the live data dir", pairs: func(src, backupDir, _ string) [][2]string {
			return [][2]string{
				{filepath.Join(src, "store"), filepath.Join(backupDir, "store")},
				{filepath.Join(src, "chunks"), filepath.Join(backupDir, "chunks")},
			}
		}},
		{name: "restore does not share files with the backup", pairs: func(_, backupDir, restored string) [][2]string {
			return [][2]string{
				{filepath.Join(backupDir, "store"), filepath.Join(restored, "store")},
				{filepath.Join(backupDir, "chunks"), filepath.Join(restored, "chunks")},
			}
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src := seedSourceDataDir(t, kv, chunks)
			backupDir := filepath.Join(root, "backup")
			restored := filepath.Join(root, "restored")

			if _, err := Create(Layout{DataDir: src}, backupDir); err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := Restore(backupDir, Layout{DataDir: restored}); err != nil {
				t.Fatalf("Restore: %v", err)
			}

			for _, pair := range tc.pairs(src, backupDir, restored) {
				assertNoSharedFiles(t, pair[0], pair[1])
			}

			leftovers, err := filepath.Glob(filepath.Join(src, ".backup-checkpoint-*"))
			if err != nil || len(leftovers) != 0 {
				t.Fatalf("checkpoint staging left behind: %v (err %v)", leftovers, err)
			}
		})
	}
}

func TestFailedCreateCleansUpAndRetrySucceeds(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}

	src := seedSourceDataDir(t, map[string][]byte{"k": []byte("v")}, map[string][]byte{"ab/cd/locked": []byte("data")})
	locked := filepath.Join(src, "chunks", "ab", "cd", "locked")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o644) })

	out := filepath.Join(t.TempDir(), "backup")
	if _, err := Create(Layout{DataDir: src}, out); err == nil {
		t.Fatalf("Create succeeded on unreadable chunk")
	}

	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("partial backup dir left behind: stat err=%v", err)
	}

	if err := os.Chmod(locked, 0o644); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	m, err := Create(Layout{DataDir: src}, out)
	if err != nil {
		t.Fatalf("retry Create: %v", err)
	}
	if m.ChunkFiles != 1 {
		t.Fatalf("chunk files = %d, want 1", m.ChunkFiles)
	}
}

func TestFailedRestoreCleansUpAndRetrySucceeds(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses file permissions")
	}

	src := seedSourceDataDir(t, map[string][]byte{"k": []byte("v")}, map[string][]byte{"ab/cd/locked": []byte("data")})
	backupDir := filepath.Join(t.TempDir(), "backup")
	if _, err := Create(Layout{DataDir: src}, backupDir); err != nil {
		t.Fatalf("Create: %v", err)
	}

	locked := filepath.Join(backupDir, "chunks", "ab", "cd", "locked")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o644) })

	dst := filepath.Join(t.TempDir(), "data")
	if _, err := Restore(backupDir, Layout{DataDir: dst}); err == nil {
		t.Fatalf("Restore succeeded on unreadable chunk")
	}

	if err := os.Chmod(locked, 0o644); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if _, err := Restore(backupDir, Layout{DataDir: dst}); err != nil {
		t.Fatalf("retry Restore: %v", err)
	}
}
