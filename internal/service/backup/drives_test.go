package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func seedDrives(t *testing.T, n int) []string {
	t.Helper()

	root := t.TempDir()
	drives := make([]string, n)
	for i := range drives {
		drives[i] = filepath.Join(root, "drive"+string(rune('a'+i)))
		writeChunks(t, drives[i], map[string][]byte{
			".hangar/format.json":       []byte(`{"index":` + string(rune('0'+i)) + `}`),
			"chunks/ab/cd/abcdef.v3_s0": bytes.Repeat([]byte{byte(i)}, 100),
		})
	}
	return drives
}

func TestCreateAndRestoreDriveSet(t *testing.T) {
	src := seedSourceDataDir(t, map[string][]byte{"bucket:alpha": []byte(`{}`)}, nil)
	drives := seedDrives(t, 3)
	out := filepath.Join(t.TempDir(), "backup")

	m, err := Create(Layout{DataDir: src, Drives: drives}, out)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if m.Drives != 3 || m.ChunkFiles != 3 || m.ChunkBytes != 300 {
		t.Fatalf("manifest = %+v, want 3 drives, 3 files, 300 bytes", m)
	}

	restoreRoot := t.TempDir()
	targets := []string{filepath.Join(restoreRoot, "x"), filepath.Join(restoreRoot, "y"), filepath.Join(restoreRoot, "z")}
	if _, err := Restore(out, Layout{DataDir: filepath.Join(restoreRoot, "data"), Drives: targets}); err != nil {
		t.Fatalf("Restore: %v", err)
	}

	for i, target := range targets {
		for _, rel := range []string{".hangar/format.json", "chunks/ab/cd/abcdef.v3_s0"} {
			want, err := os.ReadFile(filepath.Join(drives[i], rel))
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(target, rel))
			if err != nil {
				t.Fatalf("restored drive %d misses %s: %v", i, rel, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("restored drive %d has a different %s", i, rel)
			}
		}
	}
}

func TestRestoreDriveSetRefusesMismatch(t *testing.T) {
	src := seedSourceDataDir(t, map[string][]byte{"bucket:alpha": []byte(`{}`)}, nil)
	drives := seedDrives(t, 3)
	out := filepath.Join(t.TempDir(), "backup")
	if _, err := Create(Layout{DataDir: src, Drives: drives}, out); err != nil {
		t.Fatalf("Create: %v", err)
	}

	tests := []struct {
		name   string
		layout func(t *testing.T) Layout
		want   error
	}{
		{
			name: "fewer drives",
			layout: func(t *testing.T) Layout {
				return Layout{DataDir: t.TempDir(), Drives: []string{t.TempDir(), t.TempDir()}}
			},
			want: ErrDriveCountMismatch,
		},
		{
			name: "single directory",
			layout: func(t *testing.T) Layout {
				return Layout{DataDir: t.TempDir()}
			},
			want: ErrDriveCountMismatch,
		},
		{
			name: "drive already holds a set",
			layout: func(t *testing.T) Layout {
				return Layout{DataDir: t.TempDir(), Drives: seedDrives(t, 3)}
			},
			want: ErrRestoreOccupied,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Restore(out, tc.layout(t)); !errors.Is(err, tc.want) {
				t.Fatalf("Restore err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCreateRefusesMissingDrive(t *testing.T) {
	src := seedSourceDataDir(t, map[string][]byte{"bucket:alpha": []byte(`{}`)}, nil)
	drives := seedDrives(t, 3)
	if err := os.RemoveAll(drives[1]); err != nil {
		t.Fatal(err)
	}

	if _, err := Create(Layout{DataDir: src, Drives: drives}, filepath.Join(t.TempDir(), "backup")); err == nil {
		t.Fatal("Create backed up a drive set with a drive missing")
	}
}
