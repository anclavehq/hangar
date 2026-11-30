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

func openTestMirror(t *testing.T, drives *fakeDrives, copies int) *PebbleDB {
	t.Helper()

	db, err := openMirror(context.Background(), MirrorOptions{Drives: drives, Copies: copies})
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
			db := openTestMirror(t, drives, tc.copies)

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

func TestMirrorLastCopyFailureFailsWrites(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2)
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

func closeAndReopen(t *testing.T, db *PebbleDB, drives *fakeDrives, copies int) *PebbleDB {
	t.Helper()

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return openTestMirror(t, drives, copies)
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
			db := openTestMirror(t, drives, 3)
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

			db = openTestMirror(t, drives, 3)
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

func TestMirrorNeverStartsFromAStaleCopy(t *testing.T) {
	drives := newFakeDrives(t, 4)
	db := openTestMirror(t, drives, 3)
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
	db = openTestMirror(t, drives, 3)
	if v, err := db.Get([]byte("b/0004")); err != nil || string(v) != "v4" {
		t.Fatalf("latest write after restart: %q %v", v, err)
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorRefusesForeignCopy(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 2)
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
	db := openTestMirror(t, drives, 2)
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

	db = openTestMirror(t, drives, 2)
	if got := liveDrives(db); len(got) != 2 {
		t.Fatalf("live copies %v, want 2", got)
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorRemovesInterruptedRebuilds(t *testing.T) {
	drives := newFakeDrives(t, 2)
	db := openTestMirror(t, drives, 2)
	writeSome(t, db, "a", 3)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	leftover := filepath.Join(drives.DriveRoot(1), systemDirName, copyTempPrefix+"x")
	if err := os.MkdirAll(leftover, 0o755); err != nil {
		t.Fatal(err)
	}

	db = openTestMirror(t, drives, 2)
	if dirExists(leftover) {
		t.Fatal("interrupted rebuild left in place")
	}
	assertCopiesIdentical(t, db)
}

func TestMirrorSnapshotAndIteratorsReadPrimary(t *testing.T) {
	drives := newFakeDrives(t, 3)
	db := openTestMirror(t, drives, 3)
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
