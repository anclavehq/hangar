package driveset

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func drivePaths(t *testing.T, n int) []string {
	t.Helper()

	root := t.TempDir()
	paths := make([]string, n)
	for i := range paths {
		paths[i] = filepath.Join(root, "d"+string(rune('0'+i)))
	}
	return paths
}

func mustOpen(t *testing.T, paths []string, parity int) *Set {
	t.Helper()

	s, err := Open(paths, parity)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func TestOpenFormatsFreshDrives(t *testing.T) {
	paths := drivePaths(t, 4)
	s := mustOpen(t, paths, 1)

	if s.Data != 3 || s.Parity != 1 {
		t.Fatalf("geometry = %d+%d, want 3+1", s.Data, s.Parity)
	}

	for i, p := range paths {
		f, err := readFormat(p)
		if err != nil {
			t.Fatalf("drive %d format: %v", i, err)
		}
		if f.Index != i || f.SetID != s.ID || f.DriveID != s.Drive(i).ID() {
			t.Fatalf("drive %d format = %+v", i, f)
		}
	}
}

func TestReopenMatchesDrivesByFormatNotOrder(t *testing.T) {
	paths := drivePaths(t, 4)
	first := mustOpen(t, paths, 1)

	reordered := []string{paths[2], paths[0], paths[3], paths[1]}
	again := mustOpen(t, reordered, 1)

	if again.ID != first.ID {
		t.Fatalf("set id changed: %s -> %s", first.ID, again.ID)
	}
	for i, d := range again.Drives() {
		if d.Path != paths[i] || d.ID() != first.Drive(i).ID() {
			t.Fatalf("drive %d = %s (%s), want %s", i, d.Path, d.ID(), paths[i])
		}
	}
}

func TestOpenRefusesMismatchedDrives(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, paths []string) []string
		want  error
	}{
		{
			name: "drive from another set",
			setup: func(t *testing.T, paths []string) []string {
				other := drivePaths(t, 4)
				mustOpen(t, other, 1)
				return []string{paths[0], paths[1], paths[2], other[3]}
			},
			want: ErrForeignDrive,
		},
		{
			name: "same drive listed twice",
			setup: func(t *testing.T, paths []string) []string {
				return []string{paths[0], paths[1], paths[2], paths[2]}
			},
			want: ErrForeignDrive,
		},
		{
			name: "unformatted drive with data",
			setup: func(t *testing.T, paths []string) []string {
				if err := os.RemoveAll(paths[3]); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(filepath.Join(paths[3], "chunks"), 0o755); err != nil {
					t.Fatal(err)
				}
				return paths
			},
			want: ErrUnformatted,
		},
		{
			name: "drive count changed",
			setup: func(t *testing.T, paths []string) []string {
				return append(paths, filepath.Join(t.TempDir(), "extra"))
			},
			want: ErrGeometryChange,
		},
		{
			name: "too few drives to read",
			setup: func(t *testing.T, paths []string) []string {
				for _, p := range paths[1:3] {
					if err := os.RemoveAll(p); err != nil {
						t.Fatal(err)
					}
				}
				return paths
			},
			want: ErrTooFewDrives,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths := drivePaths(t, 4)
			mustOpen(t, paths, 1)

			if _, err := Open(tc.setup(t, paths), 1); !errors.Is(err, tc.want) {
				t.Fatalf("Open err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestOpenRefusesParityChange(t *testing.T) {
	paths := drivePaths(t, 6)
	mustOpen(t, paths, 2)

	if _, err := Open(paths, 1); !errors.Is(err, ErrGeometryChange) {
		t.Fatalf("Open err = %v, want ErrGeometryChange", err)
	}
}

func TestOpenRefusesNonEmptyDrivesOnFirstStart(t *testing.T) {
	paths := drivePaths(t, 3)
	if err := os.MkdirAll(paths[1], 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths[1], "photo.jpg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(paths, 1); !errors.Is(err, ErrUnformatted) {
		t.Fatalf("Open err = %v, want ErrUnformatted", err)
	}
}

func TestEmptyDriveReplacesMissingMemberAtStartup(t *testing.T) {
	paths := drivePaths(t, 4)
	first := mustOpen(t, paths, 1)

	if err := os.RemoveAll(paths[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths[1], 0o755); err != nil {
		t.Fatal(err)
	}

	again := mustOpen(t, paths, 1)
	replaced := again.Drive(1)
	if replaced.State() != StateHealing {
		t.Fatalf("replacement state = %s, want healing", replaced.State())
	}
	if replaced.ID() == first.Drive(1).ID() {
		t.Fatal("replacement kept the old drive id")
	}
	if got := again.ReplacementsPending(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("pending replacements = %v, want [1]", got)
	}

	for i, p := range paths {
		f, err := readFormat(p)
		if err != nil {
			t.Fatalf("drive %d format: %v", i, err)
		}
		if f.Drives[1] != replaced.ID() {
			t.Fatalf("drive %d still lists the replaced member", i)
		}
	}
}

func TestReplacedDriveIsRefusedWhenItComesBack(t *testing.T) {
	paths := drivePaths(t, 4)
	mustOpen(t, paths, 1)

	old := filepath.Join(t.TempDir(), "old")
	if err := os.Rename(paths[2], old); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths[2], 0o755); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, paths, 1)

	back := []string{paths[0], paths[1], old, paths[3]}
	if _, err := Open(back, 1); !errors.Is(err, ErrStaleDrive) {
		t.Fatalf("Open err = %v, want ErrStaleDrive", err)
	}
}

func TestMissingDriveStartsOfflineAndProbeBringsItBack(t *testing.T) {
	paths := drivePaths(t, 4)
	mustOpen(t, paths, 1)

	parked := filepath.Join(t.TempDir(), "parked")
	if err := os.Rename(paths[3], parked); err != nil {
		t.Fatal(err)
	}

	s := mustOpen(t, paths, 1)
	if s.Drive(3).State() != StateOffline {
		t.Fatalf("missing drive state = %s, want offline", s.Drive(3).State())
	}
	if got := s.Probe(); len(got) != 0 {
		t.Fatalf("probe changed %v while the drive is still missing", got)
	}

	if err := os.Rename(parked, paths[3]); err != nil {
		t.Fatal(err)
	}
	if got := s.Probe(); len(got) != 1 || got[0] != 3 {
		t.Fatalf("probe changed %v, want [3]", got)
	}
	if s.Drive(3).State() != StateOnline {
		t.Fatalf("returned drive state = %s, want online", s.Drive(3).State())
	}
}

func TestProbeClaimsEmptyDirectoryAfterDriveWipe(t *testing.T) {
	paths := drivePaths(t, 4)
	s := mustOpen(t, paths, 1)

	replaced := make(chan int, 1)
	s.OnReplace(func(index int) { replaced <- index })

	if err := os.RemoveAll(paths[0]); err != nil {
		t.Fatal(err)
	}
	s.Drive(0).ReportError(os.ErrNotExist)
	if s.Drive(0).State() != StateOffline {
		t.Fatalf("wiped drive state = %s, want offline", s.Drive(0).State())
	}

	if err := os.MkdirAll(paths[0], 0o755); err != nil {
		t.Fatal(err)
	}
	s.Probe()

	if got := <-replaced; got != 0 {
		t.Fatalf("replaced index = %d, want 0", got)
	}
	if s.Drive(0).State() != StateHealing {
		t.Fatalf("state = %s, want healing", s.Drive(0).State())
	}

	s.MarkHealed(0)
	if s.Drive(0).State() != StateOnline {
		t.Fatalf("state after heal = %s, want online", s.Drive(0).State())
	}
}

func TestRepeatedErrorsTakeDriveOffline(t *testing.T) {
	paths := drivePaths(t, 3)
	s := mustOpen(t, paths, 1)
	d := s.Drive(1)

	transient := errors.New("timeout")
	for i := 0; i < offlineAfterErrors-1; i++ {
		d.ReportError(transient)
	}
	if d.State() != StateOnline {
		t.Fatalf("state after %d errors = %s, want online", offlineAfterErrors-1, d.State())
	}

	d.ReportSuccess()
	d.ReportError(transient)
	if d.State() != StateOnline {
		t.Fatal("a success did not reset the error streak")
	}

	for i := 0; i < offlineAfterErrors; i++ {
		d.ReportError(transient)
	}
	if d.State() != StateOffline {
		t.Fatalf("state = %s, want offline", d.State())
	}
}
