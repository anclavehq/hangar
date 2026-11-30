package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
)

type testDrives struct {
	roots []string
}

func (d testDrives) SetID() string               { return "backup-set" }
func (d testDrives) DriveCount() int             { return len(d.roots) }
func (d testDrives) DriveRoot(i int) string      { return d.roots[i] }
func (d testDrives) DriveID(i int) string        { return fmt.Sprintf("drive-%d", i) }
func (d testDrives) DriveWritable(int) bool      { return true }
func (d testDrives) ReportDriveError(int, error) {}

func openMirrored(t *testing.T, roots []string, copies int, legacy string) *database.PebbleDB {
	t.Helper()

	db, err := database.OpenMirror(context.Background(), database.MirrorOptions{Drives: testDrives{roots: roots}, Copies: copies, LegacyStore: legacy})
	if err != nil {
		t.Fatalf("OpenMirror: %v", err)
	}
	return db
}

func TestBackupRestoreMirroredMetadata(t *testing.T) {
	tests := []struct {
		name     string
		drives   int
		copies   int
		reversed bool
	}{
		{name: "two copies on three drives", drives: 3, copies: 2},
		{name: "three copies on four drives", drives: 4, copies: 3},
		{name: "drives configured in another order than their index", drives: 4, copies: 2, reversed: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			drives := seedDrives(t, tc.drives)
			db := openMirrored(t, drives, tc.copies, "")
			want := map[string]string{"bucket:alpha": "{}", "inline:obj": "payload", "s3key:AK": "sk"}
			for k, v := range want {
				if err := db.Put([]byte(k), []byte(v)); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			for _, drive := range drives {
				writeChunks(t, drive, map[string][]byte{".hangar/secrets/master-key": []byte("key\n")})
			}

			dataDir := t.TempDir()
			out := filepath.Join(t.TempDir(), "backup")
			configured := slices.Clone(drives)
			if tc.reversed {
				slices.Reverse(configured)
			}
			layout := Layout{DataDir: dataDir, Drives: configured, MetadataCopies: database.CopyDirs(configured)}
			if _, err := Create(layout, out); err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := os.Stat(filepath.Join(out, drivesDir, "0", driveSysDir, "meta")); !os.IsNotExist(err) {
				t.Fatalf("backup copies a metadata copy per drive: %v", err)
			}

			restoreRoot := t.TempDir()
			targets := make([]string, tc.drives)
			for i := range targets {
				targets[i] = filepath.Join(restoreRoot, fmt.Sprintf("r%d", i))
			}
			restored := Layout{DataDir: filepath.Join(restoreRoot, "data"), Drives: targets, MetadataCopies: database.CopyDirs(targets)}
			if _, err := Restore(out, restored); err != nil {
				t.Fatalf("Restore: %v", err)
			}
			for _, target := range targets {
				if _, err := os.Stat(filepath.Join(target, driveSysDir, secretsDir, "master-key")); err != nil {
					t.Fatalf("secrets not restored onto %s: %v", target, err)
				}
			}

			mirror := openMirrored(t, targets, tc.copies, filepath.Join(restored.DataDir, "store"))
			defer mirror.Close()
			if st := mirror.MirrorStatus(); st.Live != tc.copies {
				t.Fatalf("restored mirror has %d live copies, want %d", st.Live, tc.copies)
			}
			for k, v := range want {
				got, err := mirror.Get([]byte(k))
				if err != nil || string(got) != v {
					t.Fatalf("restored %s = %q, %v", k, got, err)
				}
			}
		})
	}
}
