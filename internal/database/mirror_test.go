package database

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cockroachdb/pebble"
)

type fakeDrive struct {
	root     string
	id       string
	writable atomic.Bool
	errors   atomic.Int32
}

type fakeDrives struct {
	setID  string
	drives []*fakeDrive
}

// skipAsRoot skips a test that relies on directory permissions, which root ignores.
func skipAsRoot(t *testing.T) {
	t.Helper()

	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
}

func newFakeDrives(t *testing.T, n int) *fakeDrives {
	t.Helper()

	base := t.TempDir()
	f := &fakeDrives{setID: "set-a"}
	for i := range n {
		d := &fakeDrive{root: filepath.Join(base, fmt.Sprintf("d%d", i)), id: fmt.Sprintf("drive-%d", i)}
		if err := os.MkdirAll(filepath.Join(d.root, systemDirName), 0o755); err != nil {
			t.Fatal(err)
		}
		d.writable.Store(true)
		f.drives = append(f.drives, d)
	}
	return f
}

func (f *fakeDrives) SetID() string                   { return f.setID }
func (f *fakeDrives) DriveCount() int                 { return len(f.drives) }
func (f *fakeDrives) DriveRoot(i int) string          { return f.drives[i].root }
func (f *fakeDrives) DriveID(i int) string            { return f.drives[i].id }
func (f *fakeDrives) DriveWritable(i int) bool        { return f.drives[i].writable.Load() }
func (f *fakeDrives) ReportDriveError(i int, _ error) { f.drives[i].errors.Add(1) }

// replace wipes drive i and gives it a new identity, as `storage drive replace` does.
func (f *fakeDrives) replace(t *testing.T, i int) {
	t.Helper()

	d := f.drives[i]
	if err := os.RemoveAll(d.root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(d.root, systemDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	d.id += "-new"
	d.writable.Store(true)
}

func openTestMirror(t *testing.T, drives *fakeDrives, copies int, legacy string) *PebbleDB {
	t.Helper()

	db, err := openMirror(context.Background(), MirrorOptions{Drives: drives, Copies: copies, LegacyStore: legacy})
	if err != nil {
		t.Fatalf("openMirror: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func dumpDir(t *testing.T, dir string) map[string]string {
	t.Helper()

	db, err := NewPebbleDBWithSync(dir, false)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	defer db.Close()
	return dumpDB(t, db)
}

func dumpDB(t *testing.T, db *PebbleDB) map[string]string {
	t.Helper()

	it, err := db.NewIteratorWithPrefix(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer it.Close()

	out := map[string]string{}
	for it.First(); it.Valid(); it.Next() {
		out[string(it.Key())] = string(it.Value())
	}
	if err := it.Error(); err != nil {
		t.Fatal(err)
	}
	return out
}

func dumpCopy(t *testing.T, c *metaCopy) map[string]string {
	t.Helper()

	it, err := c.db.NewIter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer it.Close()

	out := map[string]string{}
	for it.First(); it.Valid(); it.Next() {
		out[string(it.Key())] = string(it.Value())
	}
	return out
}

func assertSame(t *testing.T, want, got map[string]string, what string) {
	t.Helper()

	if len(want) != len(got) {
		t.Fatalf("%s: %d keys, want %d", what, len(got), len(want))
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: key %q = %q, want %q", what, k, got[k], v)
		}
	}
}

func assertCopiesIdentical(t *testing.T, db *PebbleDB) map[string]string {
	t.Helper()

	m := db.mirror
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	if len(m.live) == 0 {
		t.Fatal("no live copy")
	}
	want := dumpCopy(t, m.live[0].cp)
	for _, c := range m.live[1:] {
		assertSame(t, want, dumpCopy(t, c.cp), fmt.Sprintf("copy on drive %d", c.drive))
	}
	if got := binaryUint(want[string(mirrorSeqKey)]); got != m.seq {
		t.Fatalf("stored sequence %d, mirror at %d", got, m.seq)
	}
	return want
}

func binaryUint(raw string) uint64 {
	if len(raw) != 8 {
		return 0
	}
	var v uint64
	for i := range 8 {
		v = v<<8 | uint64(raw[i])
	}
	return v
}

func writeSome(t *testing.T, db *PebbleDB, prefix string, n int) {
	t.Helper()

	for i := range n {
		if err := db.Put([]byte(fmt.Sprintf("%s/%04d", prefix, i)), []byte(fmt.Sprintf("v%d", i))); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
}

func liveDrives(db *PebbleDB) []int {
	m := db.mirror
	m.commitMu.Lock()
	defer m.commitMu.Unlock()

	var out []int
	for _, c := range m.live {
		out = append(out, c.drive)
	}
	return out
}

func TestMirrorWritesReachEveryCopy(t *testing.T) {
	tests := []struct {
		name   string
		drives int
		copies int
	}{
		{name: "two drives", drives: 2, copies: 2},
		{name: "three of four", drives: 4, copies: 3},
		{name: "four of four", drives: 4, copies: 4},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			drives := newFakeDrives(t, tc.drives)
			db := openTestMirror(t, drives, tc.copies, "")

			var wg sync.WaitGroup
			for w := range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for i := range 50 {
						key := []byte(fmt.Sprintf("w%d/%03d", w, i))
						if err := db.Put(key, []byte("value")); err != nil {
							t.Errorf("put: %v", err)
							return
						}
						if i%5 == 0 {
							if err := db.Delete(key); err != nil {
								t.Errorf("delete: %v", err)
								return
							}
						}
					}
				}()
			}
			wg.Wait()

			if err := db.ApplyBatch([]BatchOp{{Key: []byte("batch/a"), Value: []byte("1")}, {Key: []byte("w0/001"), Delete: true}}); err != nil {
				t.Fatal(err)
			}
			if err := db.DeleteBatch([][]byte{[]byte("w1/001"), []byte("w1/002")}); err != nil {
				t.Fatal(err)
			}
			if err := db.DeleteRange([]byte("w2/"), []byte("w2/100")); err != nil {
				t.Fatal(err)
			}

			got, err := db.Get([]byte("batch/a"))
			if err != nil || string(got) != "1" {
				t.Fatalf("read your write: %q %v", got, err)
			}

			want := assertCopiesIdentical(t, db)
			if _, ok := want["w2/003"]; ok {
				t.Fatal("range delete did not reach the copies")
			}
			if len(liveDrives(db)) != tc.copies {
				t.Fatalf("live copies %v, want %d", liveDrives(db), tc.copies)
			}
		})
	}
}

func TestMirrorCopyFailureKeepsWritingAndResyncs(t *testing.T) {
	drives := newFakeDrives(t, 4)
	db := openTestMirror(t, drives, 3, "")
	m := db.mirror

	writeSome(t, db, "before", 20)

	var failing atomic.Int32
	failing.Store(-1)
	m.beforeApply = func(drive int) error {
		if int(failing.Load()) == drive {
			return fmt.Errorf("drive %d: %w", drive, os.ErrPermission)
		}
		return nil
	}

	failing.Store(0)
	writeSome(t, db, "during", 20)

	if got := liveDrives(db); len(got) != 2 || got[0] != 1 {
		t.Fatalf("live copies %v, want [1 2]", got)
	}
	if drives.drives[0].errors.Load() == 0 {
		t.Fatal("failed copy's drive was not reported")
	}
	if db.primary.Load() != m.copies[1].cp {
		t.Fatal("reads did not move to the next copy")
	}
	if v, err := db.Get([]byte("during/0019")); err != nil || string(v) != "v19" {
		t.Fatalf("read after failover: %q %v", v, err)
	}

	state := newestState(drives)
	if state.isCurrent("drive-0") {
		t.Fatalf("state still trusts the failed copy: %+v", state)
	}

	failing.Store(-1)
	m.resyncPending(context.Background())

	if got := liveDrives(db); len(got) != 3 {
		t.Fatalf("live copies after resync %v, want 3", got)
	}
	writeSome(t, db, "after", 10)
	assertCopiesIdentical(t, db)
	if !newestState(drives).isCurrent("drive-0") {
		t.Fatal("rebuilt copy not recorded as current")
	}
}

func TestMirrorOnlineResyncReplaysConcurrentWrites(t *testing.T) {
	tests := []struct {
		name        string
		replayLimit int
		background  bool
	}{
		{name: "replay with writes running", replayLimit: replayLimitBytes, background: true},
		{name: "overflow then retry", replayLimit: 4 << 10},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			drives := newFakeDrives(t, 3)
			db := openTestMirror(t, drives, 3, "")
			m := db.mirror
			m.replayLimit = tc.replayLimit

			writeSome(t, db, "base", 50)

			m.commitMu.Lock()
			m.retire([]*mirrorCopy{m.copies[2]}, copyStale)
			m.commitMu.Unlock()
			writeSome(t, db, "missed", 30)

			attempts := 0
			m.afterCheckpoint = func() {
				attempts++
				if attempts == 1 {
					writeSome(t, db, "racing", 200)
				}
			}

			var wg sync.WaitGroup
			stop := make(chan struct{})
			if !tc.background {
				close(stop)
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; tc.background; i++ {
					select {
					case <-stop:
						return
					default:
					}
					if err := db.Put([]byte(fmt.Sprintf("bg/%06d", i)), []byte("x")); err != nil {
						t.Errorf("background put: %v", err)
						return
					}
				}
			}()

			err := m.resync(context.Background(), m.copies[2])
			if tc.background {
				close(stop)
			}
			wg.Wait()
			if err != nil {
				t.Fatalf("resync: %v", err)
			}
			if !tc.background && attempts != 2 {
				t.Fatalf("rebuild attempts %d, want 2", attempts)
			}

			if got := liveDrives(db); len(got) != 3 {
				t.Fatalf("live copies %v, want 3", got)
			}
			writeSome(t, db, "after", 5)
			want := assertCopiesIdentical(t, db)
			if _, ok := want["racing/0199"]; !ok {
				t.Fatal("writes made during the checkpoint are missing")
			}
		})
	}
}

func TestMirrorWipedCopyIsRebuilt(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 2, "")
	m := db.mirror

	writeSome(t, db, "a", 30)

	if err := os.RemoveAll(copyDir(drives.DriveRoot(0))); err != nil {
		t.Fatal(err)
	}
	m.checkCopies()
	if got := liveDrives(db); len(got) != 1 || got[0] != 1 {
		t.Fatalf("live copies %v, want [1]", got)
	}

	writeSome(t, db, "b", 30)
	m.resyncPending(context.Background())
	if got := liveDrives(db); len(got) != 2 {
		t.Fatalf("live copies after rebuild %v, want 2", got)
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorLastCopyFailureFailsWrites(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2, "")
	m := db.mirror

	writeSome(t, db, "a", 5)
	m.beforeApply = func(drive int) error { return fmt.Errorf("drive %d: %w", drive, os.ErrPermission) }

	err := db.Put([]byte("lost"), []byte("x"))
	if !errors.Is(err, ErrNoMetadataCopy) {
		t.Fatalf("put with every copy failing: %v, want ErrNoMetadataCopy", err)
	}
	if err := db.Put([]byte("lost2"), []byte("x")); !errors.Is(err, ErrNoMetadataCopy) {
		t.Fatalf("put after the last copy left: %v", err)
	}
	if _, err := db.Get([]byte("a/0001")); !errors.Is(err, ErrNoMetadataCopy) {
		t.Fatalf("read without a copy: %v", err)
	}
	if !newestState(drives).isCurrent("drive-1") {
		t.Fatal("the last copies must stay trusted for the next start")
	}
}

func TestMirrorEncodeFailureFailsOnlyItsRequest(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2, "")
	m := db.mirror

	m.beforeEncode = func(ops []BatchOp) error {
		if string(ops[0].Key) == "bad" {
			return errors.New("unencodable")
		}
		return nil
	}

	good := &commitRequest{ops: []BatchOp{{Key: []byte("good"), Value: []byte("v")}}, signal: make(chan bool, 1)}
	bad := &commitRequest{ops: []BatchOp{{Key: []byte("bad"), Value: []byte("v")}}, signal: make(chan bool, 1)}
	m.queue = []*commitRequest{good, bad}
	m.leading = true
	m.lead(good)

	if good.err != nil {
		t.Fatalf("valid request grouped with an unencodable one: %v", good.err)
	}
	if bad.err == nil {
		t.Fatal("unencodable request reported no error")
	}
	if v, err := db.Get([]byte("good")); err != nil || string(v) != "v" {
		t.Fatalf("valid request not written: %q %v", v, err)
	}
}

func TestMirrorUnrecordedWriteIsReportedAsApplied(t *testing.T) {
	skipAsRoot(t)
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2, "")
	m := db.mirror

	m.beforeApply = func(drive int) error {
		if drive == 1 {
			return fmt.Errorf("drive %d: %w", drive, os.ErrPermission)
		}
		return nil
	}
	for _, d := range drives.drives {
		dir := filepath.Join(d.root, systemDirName)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}

	err := db.Put([]byte("k"), []byte("v"))
	if !errors.Is(err, ErrMetadataUnrecorded) || !errors.Is(err, ErrNoMetadataCopy) {
		t.Fatalf("put with no drive taking the record: %v, want ErrMetadataUnrecorded", err)
	}
	if v, err := db.Get([]byte("k")); err != nil || string(v) != "v" {
		t.Fatalf("applied write not served: %q %v", v, err)
	}
}

func TestMirrorHealthyWriteDoesNotWakeCopyChecks(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2, "")

	writeSome(t, db, "a", 3)

	select {
	case <-db.mirror.kick:
		t.Fatal("a write that every copy took woke the copy checks")
	default:
	}
}

func TestMirrorRejoinsLastCopiesWithoutRestart(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 3, "")
	m := db.mirror

	writeSome(t, db, "a", 5)
	m.beforeApply = func(drive int) error {
		if drive == 2 {
			return fmt.Errorf("drive %d: %w", drive, os.ErrPermission)
		}
		return nil
	}
	writeSome(t, db, "b", 5)

	var down atomic.Bool
	down.Store(true)
	m.beforeApply = func(drive int) error {
		if down.Load() {
			return fmt.Errorf("drive %d: %w", drive, os.ErrPermission)
		}
		return nil
	}
	if err := db.Put([]byte("lost"), []byte("x")); !errors.Is(err, ErrNoMetadataCopy) {
		t.Fatalf("put with every copy failing: %v, want ErrNoMetadataCopy", err)
	}

	down.Store(false)
	m.rejoinLast()

	if got := liveDrives(db); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("live copies after rejoin %v, want [0 1]", got)
	}
	if v, err := db.Get([]byte("b/0004")); err != nil || string(v) != "v4" {
		t.Fatalf("read after rejoin: %q %v", v, err)
	}
	if err := db.Put([]byte("back"), []byte("y")); err != nil {
		t.Fatalf("put after rejoin: %v", err)
	}

	m.resyncPending(context.Background())
	if got := liveDrives(db); len(got) != 3 {
		t.Fatalf("live copies after resync %v, want 3", got)
	}
	assertCopiesIdentical(t, db)
}

func closeAndReopen(t *testing.T, db *PebbleDB, drives *fakeDrives, copies int) *PebbleDB {
	t.Helper()

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return openTestMirror(t, drives, copies, "")
}

func TestMirrorStartupRebuildsLaggingCopy(t *testing.T) {
	tests := []struct {
		name    string
		ahead   []int
		missing string
	}{
		{name: "one copy ahead", ahead: []int{1}},
		{name: "two copies ahead", ahead: []int{0, 2}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			drives := newFakeDrives(t, 3)
			db := openTestMirror(t, drives, 3, "")
			writeSome(t, db, "a", 20)
			seq := db.mirror.seq
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			for _, i := range tc.ahead {
				direct, err := NewPebbleDBWithSync(copyDir(drives.DriveRoot(i)), true)
				if err != nil {
					t.Fatal(err)
				}
				err = direct.ApplyBatch([]BatchOp{{Key: []byte("crash/key"), Value: []byte("half")}, {Key: mirrorSeqKey, Value: encodeSeq(seq + 1)}})
				if err != nil {
					t.Fatal(err)
				}
				if err := direct.Close(); err != nil {
					t.Fatal(err)
				}
			}

			db = openTestMirror(t, drives, 3, "")
			if db.mirror.seq != seq+1 {
				t.Fatalf("mirror at %d, want %d", db.mirror.seq, seq+1)
			}
			want := assertCopiesIdentical(t, db)
			if want["crash/key"] != "half" {
				t.Fatal("the most recent copy did not win")
			}
		})
	}
}

func TestMirrorRestartWithDriveMissingThenReplaced(t *testing.T) {
	drives := newFakeDrives(t, 4)
	db := openTestMirror(t, drives, 3, "")
	writeSome(t, db, "a", 20)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	drives.drives[0].writable.Store(false)
	db = openTestMirror(t, drives, 3, "")
	if got := liveDrives(db); len(got) != 2 || got[0] != 1 {
		t.Fatalf("degraded live copies %v, want [1 2]", got)
	}
	writeSome(t, db, "b", 20)
	if v, err := db.Get([]byte("a/0003")); err != nil || string(v) != "v3" {
		t.Fatalf("degraded read: %q %v", v, err)
	}
	if st := db.MirrorStatus(); st.Live != 2 || st.Members[0].State != "missing" {
		t.Fatalf("status %+v", st)
	}

	drives.replace(t, 0)
	db.mirror.resyncPending(context.Background())
	if got := liveDrives(db); len(got) != 3 || got[0] != 0 {
		t.Fatalf("live copies after replace %v", got)
	}
	if db.primary.Load() != db.mirror.copies[0].cp {
		t.Fatal("reads did not return to the lowest copy")
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorNeverStartsFromAStaleCopy(t *testing.T) {
	drives := newFakeDrives(t, 4)
	db := openTestMirror(t, drives, 3, "")
	writeSome(t, db, "a", 5)

	db.mirror.beforeApply = func(drive int) error {
		if drive == 0 {
			return os.ErrPermission
		}
		return nil
	}
	writeSome(t, db, "b", 5)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	drives.drives[1].writable.Store(false)
	drives.drives[2].writable.Store(false)
	_, err := openMirror(context.Background(), MirrorOptions{Drives: drives, Copies: 3})
	if !errors.Is(err, ErrMetadataBehind) {
		t.Fatalf("open with only the stale copy: %v, want ErrMetadataBehind", err)
	}

	drives.drives[2].writable.Store(true)
	db = openTestMirror(t, drives, 3, "")
	if v, err := db.Get([]byte("b/0004")); err != nil || string(v) != "v4" {
		t.Fatalf("latest write after restart: %q %v", v, err)
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorRefusesForeignCopy(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 2, "")
	writeSome(t, db, "a", 3)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	other := &fakeDrives{setID: "set-b", drives: drives.drives}
	_, err := openMirror(context.Background(), MirrorOptions{Drives: other, Copies: 2})
	if !errors.Is(err, ErrForeignMetadata) {
		t.Fatalf("open with a foreign copy: %v, want ErrForeignMetadata", err)
	}
}

func TestMirrorRebuildsUnreadableCopy(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 2, "")
	writeSome(t, db, "a", 10)
	db = closeAndReopen(t, db, drives, 2)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	dir := copyDir(drives.DriveRoot(1))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "MANIFEST") {
			if err := os.WriteFile(filepath.Join(dir, e.Name()), []byte("garbage"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	db = openTestMirror(t, drives, 2, "")
	if got := liveDrives(db); len(got) != 2 {
		t.Fatalf("live copies %v, want 2", got)
	}
	assertCopiesIdentical(t, db)
}

func newLegacyStore(t *testing.T, keys map[string]string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "store")
	db, err := NewPebbleDBWithSync(path, true)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range keys {
		if err := db.Put([]byte(k), []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMirrorMigratesLegacyStore(t *testing.T) {
	keys := map[string]string{"bucket:a": "1", "inline:x": strings.Repeat("p", 4096), "s3key:AK": "secret"}
	legacy := newLegacyStore(t, keys)
	drives := newFakeDrives(t, 4)

	db := openTestMirror(t, drives, 3, legacy)
	for k, v := range keys {
		got, err := db.Get([]byte(k))
		if err != nil || string(got) != v {
			t.Fatalf("migrated %s: %q %v", k, got, err)
		}
	}
	assertCopiesIdentical(t, db)

	if dirExists(legacy) {
		t.Fatal("legacy store still in place")
	}
	moved, _ := filepath.Glob(legacy + ".migrated-*")
	if len(moved) != 1 {
		t.Fatalf("migrated store kept as %v", moved)
	}

	db = closeAndReopen(t, db, drives, 3)
	if got, err := db.Get([]byte("bucket:a")); err != nil || string(got) != "1" {
		t.Fatalf("after restart: %q %v", got, err)
	}
}

func TestMirrorMigrationConflicts(t *testing.T) {
	t.Run("unmigrated store next to copies", func(t *testing.T) {
		drives := newFakeDrives(t, 3)
		db := openTestMirror(t, drives, 2, "")
		writeSome(t, db, "a", 2)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		legacy := newLegacyStore(t, map[string]string{"k": "v"})
		_, err := openMirror(context.Background(), MirrorOptions{Drives: drives, Copies: 2, LegacyStore: legacy})
		if !errors.Is(err, ErrMetadataConflict) {
			t.Fatalf("open: %v, want ErrMetadataConflict", err)
		}
		if !dirExists(legacy) {
			t.Fatal("conflicting store was moved")
		}
	})

	t.Run("store migrated to another set", func(t *testing.T) {
		legacy := newLegacyStore(t, map[string]string{"k": "v"})
		db := openTestMirror(t, newFakeDrives(t, 2), 2, legacy)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		moved, _ := filepath.Glob(legacy + ".migrated-*")
		if err := os.Rename(moved[0], legacy); err != nil {
			t.Fatal(err)
		}

		other := newFakeDrives(t, 2)
		other.setID = "set-b"
		_, err := openMirror(context.Background(), MirrorOptions{Drives: other, Copies: 2, LegacyStore: legacy})
		if !errors.Is(err, ErrMetadataConflict) {
			t.Fatalf("open: %v, want ErrMetadataConflict", err)
		}
	})

	t.Run("interrupted migration resumes", func(t *testing.T) {
		legacy := newLegacyStore(t, map[string]string{"k": "v"})
		drives := newFakeDrives(t, 3)

		db, err := NewPebbleDBWithSync(legacy, true)
		if err != nil {
			t.Fatal(err)
		}
		m := newMirror(MirrorOptions{Drives: drives, Copies: 2})
		if err := m.stampLegacy(&candidate{cp: db.primary.Load()}); err != nil {
			t.Fatal(err)
		}
		cp, err := installCheckpoint(db.primary.Load(), drives.DriveRoot(0), m.memory)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(cp.close(), db.Close()); err != nil {
			t.Fatal(err)
		}

		mirrored := openTestMirror(t, drives, 2, legacy)
		if got, err := mirrored.Get([]byte("k")); err != nil || string(got) != "v" {
			t.Fatalf("resumed migration: %q %v", got, err)
		}
		assertCopiesIdentical(t, mirrored)
		if dirExists(legacy) {
			t.Fatal("legacy store still in place")
		}
	})
}

func TestMirrorRemovesInterruptedRebuilds(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2, "")
	writeSome(t, db, "a", 3)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	leftover := filepath.Join(drives.DriveRoot(1), systemDirName, copyTempPrefix+"x")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}

	db = openTestMirror(t, drives, 2, "")
	if dirExists(leftover) {
		t.Fatal("interrupted rebuild left in place")
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorSnapshotAndIteratorsReadPrimary(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 3, "")
	writeSome(t, db, "a", 10)

	snap, err := db.NewSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	writeSome(t, db, "b", 3)

	it, err := snap.NewIteratorWithPrefix([]byte("b/"))
	if err != nil {
		t.Fatal(err)
	}
	if it.First() {
		t.Fatal("snapshot sees a later write")
	}
	if err := errors.Join(it.Close(), snap.Close()); err != nil {
		t.Fatal(err)
	}

	cp := filepath.Join(t.TempDir(), "cp")
	if err := db.Checkpoint(cp); err != nil {
		t.Fatal(err)
	}
	got := dumpDir(t, cp)
	if !bytes.Equal([]byte(got["b/0002"]), []byte("v2")) {
		t.Fatal("checkpoint misses a write")
	}
}

func TestMirrorCloseRejectsWrites(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db, err := OpenMirror(context.Background(), MirrorOptions{Drives: drives, Copies: 2})
	if err != nil {
		t.Fatal(err)
	}
	writeSome(t, db, "a", 3)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := db.Put([]byte("x"), []byte("y")); !errors.Is(err, ErrClosed) {
		t.Fatalf("put after close: %v", err)
	}
	if _, err := db.Get([]byte("a/0001")); !errors.Is(err, ErrNoMetadataCopy) && !errors.Is(err, ErrClosed) {
		t.Fatalf("get after close: %v", err)
	}
	if _, err := db.Get([]byte("x")); errors.Is(err, pebble.ErrNotFound) {
		t.Fatal("closed mirror answered a read")
	}
}

func TestMirrorNeverRecreatesAWipedDriveRoot(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 2, "")
	writeSome(t, db, "a", 5)

	root := drives.DriveRoot(0)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	db.mirror.checkCopies()
	db.mirror.resyncPending(context.Background())

	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("rebuild recreated the wiped drive root: %v", err)
	}
	if got := liveDrives(db); len(got) != 1 || got[0] != 1 {
		t.Fatalf("live copies %v, want [1]", got)
	}
	writeSome(t, db, "b", 5)
}

func TestMirrorReadFailureOfTheLastCopyKeepsItTrusted(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2, "")
	m := db.mirror
	writeSome(t, db, "a", 3)

	m.commitMu.Lock()
	m.retire([]*mirrorCopy{m.copies[1]}, copyStale)
	if err := m.publishState(); err != nil {
		t.Fatal(err)
	}
	m.commitMu.Unlock()

	m.failedRead(m.copies[0].cp, os.ErrPermission)

	if got := liveDrives(db); len(got) != 0 {
		t.Fatalf("live copies %v, want none", got)
	}
	if !newestState(drives).isCurrent("drive-0") {
		t.Fatal("losing the last copy to a read error made it untrusted for the next start")
	}
}

func TestMirrorOnlineResyncFinishesUnderSteadyWrites(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 3, "")
	m := db.mirror
	writeSome(t, db, "base", 20)

	m.commitMu.Lock()
	m.retire([]*mirrorCopy{m.copies[2]}, copyStale)
	m.commitMu.Unlock()

	const maxWrites = 300
	rounds := 0
	m.afterReplay = func() {
		rounds++
		if rounds <= maxWrites {
			if err := db.Put([]byte(fmt.Sprintf("steady/%04d", rounds)), []byte("x")); err != nil {
				t.Errorf("put during the rebuild: %v", err)
			}
		}
	}
	m.afterCheckpoint = func() { writeSome(t, db, "racing", 5) }

	if err := m.resync(context.Background(), m.copies[2]); err != nil {
		t.Fatalf("resync: %v", err)
	}
	if rounds >= maxWrites {
		t.Fatalf("the rebuild replayed %d rounds: it waited for the writes to stop", rounds)
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorRetriesAFailedStateRecord(t *testing.T) {
	skipAsRoot(t)
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 3, "")
	m := db.mirror
	writeSome(t, db, "a", 3)

	setSystemDirMode := func(mode os.FileMode) {
		for _, d := range drives.drives {
			if err := os.Chmod(filepath.Join(d.root, systemDirName), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	setSystemDirMode(0o555)
	t.Cleanup(func() { setSystemDirMode(0o755) })

	m.beforeApply = func(drive int) error {
		if drive == 0 {
			return os.ErrPermission
		}
		return nil
	}
	if err := db.Put([]byte("k1"), []byte("v")); err == nil {
		t.Fatal("a write was acknowledged while the departure of a copy could not be recorded")
	}
	if err := db.Put([]byte("k2"), []byte("v")); err == nil {
		t.Fatal("a later write was acknowledged while the mirror state still trusts the failed copy")
	}

	setSystemDirMode(0o755)
	if err := db.Put([]byte("k3"), []byte("v")); err != nil {
		t.Fatalf("put once the state can be recorded: %v", err)
	}
	if newestState(drives).isCurrent("drive-0") {
		t.Fatal("state still trusts the failed copy")
	}
}
