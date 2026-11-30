package driveset

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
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
		if d.Path() != paths[i] || d.ID() != first.Drive(i).ID() {
			t.Fatalf("drive %d = %s (%s), want %s", i, d.Path(), d.ID(), paths[i])
		}
	}
	if got := again.Paths(); !slices.Equal(got, paths) {
		t.Fatalf("paths %v, want them by format index %v", got, paths)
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

func TestReplaceTakesTheEmptyDirectoryOfAMissingMember(t *testing.T) {
	paths := drivePaths(t, 4)
	first := mustOpen(t, paths, 1)

	if err := os.RemoveAll(paths[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths[1], 0o755); err != nil {
		t.Fatal(err)
	}

	again := mustOpen(t, paths, 1)
	if state := again.Drive(1).State(); state != StateMissing {
		t.Fatalf("empty directory state = %s, want missing", state)
	}

	replaced := make(chan int, 1)
	again.OnReplace(func(index int) { replaced <- index })

	index, err := again.Replace(paths[1])
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if index != 1 || <-replaced != 1 {
		t.Fatalf("replaced index = %d, want 1", index)
	}

	drive := again.Drive(1)
	if drive.State() != StateHealing {
		t.Fatalf("replacement state = %s, want healing", drive.State())
	}
	if drive.ID() == first.Drive(1).ID() {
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
		if f.Drives[1] != drive.ID() {
			t.Fatalf("drive %d still lists the replaced member", i)
		}
	}

	again.MarkHealed(1)
	if drive.State() != StateOnline {
		t.Fatalf("state after heal = %s, want online", drive.State())
	}
}

func TestReplaceRefuses(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, s *Set, paths []string) string
		want  error
	}{
		{
			name:  "a path outside the set",
			setup: func(t *testing.T, _ *Set, _ []string) string { return t.TempDir() },
			want:  ErrUnknownDrive,
		},
		{
			name:  "an online drive",
			setup: func(*testing.T, *Set, []string) string { return "" },
			want:  ErrDriveNotMissing,
		},
		{
			name: "a directory that holds files",
			setup: func(t *testing.T, s *Set, paths []string) string {
				wipeDrive(t, s, paths[2])
				if err := os.WriteFile(filepath.Join(paths[2], "notes.txt"), []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
				return paths[2]
			},
			want: ErrUnformatted,
		},
		{
			name: "a drive of another set",
			setup: func(t *testing.T, s *Set, paths []string) string {
				wipeDrive(t, s, paths[2])
				other := drivePaths(t, 3)
				mustOpen(t, other, 1)
				if err := os.RemoveAll(paths[2]); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(other[0], paths[2]); err != nil {
					t.Fatal(err)
				}
				return paths[2]
			},
			want: ErrForeignDrive,
		},
		{
			name: "the missing drive itself, back with its format",
			setup: func(t *testing.T, s *Set, paths []string) string {
				s.Drive(2).ReportError(syscall.EIO)
				return paths[2]
			},
			want: ErrDriveNotMissing,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			paths := drivePaths(t, 4)
			s := mustOpen(t, paths, 1)

			path := tc.setup(t, s, paths)
			if path == "" {
				path = paths[0]
			}
			if _, err := s.Replace(path); !errors.Is(err, tc.want) {
				t.Fatalf("Replace err = %v, want %v", err, tc.want)
			}
		})
	}
}

func wipeDrive(t *testing.T, s *Set, path string) {
	t.Helper()

	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	s.Probe()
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
	if _, err := mustOpen(t, paths, 1).Replace(paths[2]); err != nil {
		t.Fatalf("Replace: %v", err)
	}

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

func TestProbeReportsAWipedDriveMissing(t *testing.T) {
	paths := drivePaths(t, 4)
	s := mustOpen(t, paths, 1)

	if err := os.RemoveAll(paths[0]); err != nil {
		t.Fatal(err)
	}
	s.Probe()
	if state := s.Drive(0).State(); state != StateOffline {
		t.Fatalf("wiped drive state = %s, want offline", state)
	}

	if err := os.MkdirAll(paths[0], 0o755); err != nil {
		t.Fatal(err)
	}
	if changed := s.Probe(); len(changed) != 0 {
		t.Fatalf("probe brought back %v from an empty directory", changed)
	}
	if state := s.Drive(0).State(); state != StateMissing {
		t.Fatalf("state = %s, want missing", state)
	}
	if s.Drive(0).Writable() {
		t.Fatal("a missing drive takes writes")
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

func TestEmptyDirectoryIsNeverClaimedWithoutAnExplicitReplace(t *testing.T) {
	tests := []struct {
		name string
		find func(t *testing.T, paths []string) *Set
	}{
		{
			name: "at startup",
			find: func(t *testing.T, paths []string) *Set {
				return mustOpen(t, paths, 1)
			},
		},
		{
			name: "by a probe",
			find: func(t *testing.T, paths []string) *Set {
				s := mustOpen(t, paths, 1)
				if err := os.MkdirAll(paths[1], 0o755); err != nil {
					t.Fatal(err)
				}
				s.Probe()
				return s
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			paths := drivePaths(t, 4)
			first := mustOpen(t, paths, 1)
			oldID := first.Drive(1).ID()

			if err := os.RemoveAll(paths[1]); err != nil {
				t.Fatal(err)
			}
			if tc.name == "at startup" {
				if err := os.MkdirAll(paths[1], 0o755); err != nil {
					t.Fatal(err)
				}
			}

			s := tc.find(t, paths)
			if state := s.Drive(1).State(); state == StateHealing || state == StateOnline {
				t.Fatalf("empty directory state = %s, want it left out of the set", state)
			}
			if _, err := readFormat(paths[1]); err == nil {
				t.Fatal("empty directory was formatted without a replace")
			}
			f, err := readFormat(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			if f.Drives[1] != oldID {
				t.Fatal("the other drives already forgot the missing member")
			}
		})
	}
}

func fakeDevices(t *testing.T, devices map[string]uint64) {
	t.Helper()

	previous := lookupDevice
	lookupDevice = func(path string) (uint64, bool) {
		dev, ok := devices[path]
		if !ok {
			return previous(path)
		}
		return dev, true
	}
	t.Cleanup(func() { lookupDevice = previous })
}

func TestDriveOnTheParentDeviceIsRefusedWhenTheOthersAreMounted(t *testing.T) {
	tests := []struct {
		name      string
		candidate uint64
		others    []uint64
		wantErr   bool
	}{
		{name: "unmounted mount point next to mounted drives", candidate: 1, others: []uint64{11, 12, 13}, wantErr: true},
		{name: "mounted drive next to mounted drives", candidate: 14, others: []uint64{11, 12, 13}},
		{name: "every drive on the root filesystem", candidate: 1, others: []uint64{1, 1, 1}},
		{name: "two drives sharing a device", candidate: 1, others: []uint64{11, 11, 13}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			paths := drivePaths(t, 4)
			for _, p := range paths {
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
			}

			devices := map[string]uint64{"/": 1, filepath.Dir(paths[0]): 1, paths[3]: tc.candidate}
			for i, dev := range tc.others {
				devices[paths[i]] = dev
			}
			fakeDevices(t, devices)

			_, err := Open(paths, 1)
			if tc.wantErr != errors.Is(err, ErrNotMounted) {
				t.Fatalf("Open err = %v, want ErrNotMounted: %v", err, tc.wantErr)
			}
		})
	}
}

func TestReplaceRefusesAnUnmountedMountPoint(t *testing.T) {
	paths := drivePaths(t, 4)
	s := mustOpen(t, paths, 1)
	wipeDrive(t, s, paths[1])

	fakeDevices(t, map[string]uint64{"/": 1, filepath.Dir(paths[0]): 1, paths[0]: 10, paths[1]: 1, paths[2]: 12, paths[3]: 13})

	if _, err := s.Replace(paths[1]); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("Replace err = %v, want ErrNotMounted", err)
	}
	if _, err := readFormat(paths[1]); err == nil {
		t.Fatal("unmounted mount point was formatted")
	}
}

func replaceAfterWipe(t *testing.T, paths []string, index int) *Set {
	t.Helper()

	if err := os.RemoveAll(paths[index]); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths[index], 0o755); err != nil {
		t.Fatal(err)
	}
	s := mustOpen(t, paths, 1)
	if _, err := s.Replace(paths[index]); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	return s
}

func TestRefillPendingSurvivesARestart(t *testing.T) {
	paths := drivePaths(t, 4)
	mustOpen(t, paths, 1)
	replaceAfterWipe(t, paths, 1)

	again := mustOpen(t, paths, 1)
	if state := again.Drive(1).State(); state != StateHealing {
		t.Fatalf("replacement state after restart = %s, want healing", state)
	}
	if got := again.ReplacementsPending(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("pending replacements after restart = %v, want [1]", got)
	}

	again.MarkHealed(1)
	if state := mustOpen(t, paths, 1).Drive(1).State(); state != StateOnline {
		t.Fatalf("refilled drive state after restart = %s, want online", state)
	}
}

func TestRefillPendingSurvivesAnOfflineBlip(t *testing.T) {
	paths := drivePaths(t, 4)
	mustOpen(t, paths, 1)
	s := replaceAfterWipe(t, paths, 1)

	refills := make(chan int, 1)
	s.OnReplace(func(index int) { refills <- index })

	d := s.Drive(1)
	for range offlineAfterErrors {
		d.ReportError(errors.New("timeout"))
	}
	if d.State() != StateOffline {
		t.Fatalf("state = %s, want offline", d.State())
	}

	if got := s.Probe(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("probe changed %v, want [1]", got)
	}
	if d.State() != StateHealing {
		t.Fatalf("state after the blip = %s, want healing", d.State())
	}
	select {
	case index := <-refills:
		if index != 1 {
			t.Fatalf("refill requested for drive %d, want 1", index)
		}
	default:
		t.Fatal("the returning drive did not ask for its refill")
	}
}

func failFormatWrites(t *testing.T, failing string) {
	t.Helper()

	original := storeFormat
	storeFormat = func(root string, f Format) error {
		if root != failing {
			return original(root, f)
		}
		if err := os.MkdirAll(filepath.Join(root, SystemDirName), 0o755); err != nil {
			return err
		}
		return syscall.ENOSPC
	}
	t.Cleanup(func() { storeFormat = original })
}

func TestReplaceRollsBackWhenTheNewDriveCannotBeFormatted(t *testing.T) {
	paths := drivePaths(t, 4)
	mustOpen(t, paths, 1)
	wipeDrive(t, mustOpen(t, paths, 1), paths[1])

	s := mustOpen(t, paths, 1)
	oldID := s.Drive(1).ID()
	oldGeneration := s.generation

	failFormatWrites(t, paths[1])
	if _, err := s.Replace(paths[1]); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("Replace err = %v, want ENOSPC", err)
	}

	if d := s.Drive(1); d.State() != StateMissing || d.ID() != oldID {
		t.Fatalf("drive after failed replace = %s %s, want missing %s", d.State(), d.ID(), oldID)
	}
	if s.members[1] != oldID || s.generation != oldGeneration || len(s.refilling) != 0 {
		t.Fatalf("membership after failed replace = %v gen %d refilling %v", s.members, s.generation, s.refilling)
	}
	if found := inspect(paths[1]); found.kind != kindEmpty {
		t.Fatalf("new drive after failed replace is %v, want empty", found.kind)
	}

	storeFormat = writeFormat
	if _, err := s.Replace(paths[1]); err != nil {
		t.Fatalf("Replace after the failure cleared: %v", err)
	}
}

func TestReplaceSucceedsWhenAnotherDriveMissesTheNewFormat(t *testing.T) {
	paths := drivePaths(t, 4)
	mustOpen(t, paths, 1)
	wipeDrive(t, mustOpen(t, paths, 1), paths[1])

	s := mustOpen(t, paths, 1)
	failFormatWrites(t, paths[3])
	if _, err := s.Replace(paths[1]); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if state := s.Drive(1).State(); state != StateHealing {
		t.Fatalf("replacement state = %s, want healing", state)
	}

	storeFormat = writeFormat
	again := mustOpen(t, paths, 1)
	if state := again.Drive(1).State(); state != StateHealing {
		t.Fatalf("replacement state after restart = %s, want healing", state)
	}
	if again.Drive(1).ID() != s.Drive(1).ID() {
		t.Fatal("restart lost the replacement's identity")
	}
}

func TestDrivesUnreachableAtStartupComeBackAtTheirOwnIndex(t *testing.T) {
	paths := drivePaths(t, 5)
	mustOpen(t, paths, 2)

	parked := filepath.Join(t.TempDir(), "parked")
	if err := os.MkdirAll(parked, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{1, 2} {
		if err := os.Rename(paths[i], filepath.Join(parked, filepath.Base(paths[i]))); err != nil {
			t.Fatal(err)
		}
	}

	shuffled := []string{paths[0], paths[2], paths[1], paths[3], paths[4]}
	s := mustOpen(t, shuffled, 2)

	for _, i := range []int{1, 2} {
		if err := os.Rename(filepath.Join(parked, filepath.Base(paths[i])), paths[i]); err != nil {
			t.Fatal(err)
		}
	}
	s.Probe()

	for _, i := range []int{1, 2} {
		d := s.Drive(i)
		if d.State() != StateOnline || d.Path() != paths[i] {
			t.Fatalf("drive %d = %s at %s, want online at %s", i, d.State(), d.Path(), paths[i])
		}
	}
}
