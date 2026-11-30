package database

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/cockroachdb/pebble"
)

type countingDecoder struct {
	calls int
}

func (d *countingDecoder) decode(raw []byte) (string, error) {
	d.calls++
	return string(raw), nil
}

func openTestDB(t *testing.T) *PebbleDB {
	t.Helper()

	db, err := NewPebbleDBWithSync(t.TempDir(), false)
	if err != nil {
		t.Fatalf("open pebble: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestRecordCacheSeesEveryWritePath(t *testing.T) {
	key := []byte("record:a")

	tests := []struct {
		name  string
		write func(db *PebbleDB) error
		want  string
		found bool
	}{
		{name: "put", write: func(db *PebbleDB) error { return db.Put(key, []byte("v2")) }, want: "v2", found: true},
		{name: "silent put", write: func(db *PebbleDB) error { return db.PutSilent(key, []byte("v2")) }, want: "v2", found: true},
		{name: "batch put", write: func(db *PebbleDB) error {
			return db.ApplyBatch([]BatchOp{{Key: key, Value: []byte("v2")}})
		}, want: "v2", found: true},
		{name: "delete", write: func(db *PebbleDB) error { return db.Delete(key) }},
		{name: "silent delete", write: func(db *PebbleDB) error { return db.DeleteSilent(key) }},
		{name: "batch delete", write: func(db *PebbleDB) error { return db.DeleteBatch([][]byte{key}) }},
		{name: "batch op delete", write: func(db *PebbleDB) error {
			return db.ApplyBatch([]BatchOp{{Key: key, Delete: true}})
		}},
		{name: "unrelated key keeps value", write: func(db *PebbleDB) error {
			return db.Put([]byte("record:b"), []byte("other"))
		}, want: "v1", found: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			cache := NewRecordCache[string]()
			decoder := &countingDecoder{}

			if err := db.Put(key, []byte("v1")); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if got, err := cache.Get(db, key, decoder.decode); err != nil || got != "v1" {
				t.Fatalf("first read = %q, %v; want v1", got, err)
			}

			if err := tc.write(db); err != nil {
				t.Fatalf("write: %v", err)
			}

			got, err := cache.Get(db, key, decoder.decode)
			if !tc.found {
				if !errors.Is(err, pebble.ErrNotFound) {
					t.Fatalf("read after delete = %q, %v; want ErrNotFound", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("read after write = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestRecordCacheAvoidsRepeatedWork(t *testing.T) {
	key := []byte("record:a")

	tests := []struct {
		name        string
		between     func(t *testing.T, db *PebbleDB)
		wantDecodes int
	}{
		{name: "no write serves the cached value", between: func(*testing.T, *PebbleDB) {}, wantDecodes: 1},
		{name: "unchanged bytes skip decoding", between: func(t *testing.T, db *PebbleDB) {
			if err := db.Put([]byte("record:b"), []byte("other")); err != nil {
				t.Fatalf("unrelated put: %v", err)
			}
		}, wantDecodes: 1},
		{name: "changed bytes decode again", between: func(t *testing.T, db *PebbleDB) {
			if err := db.Put(key, []byte("v2")); err != nil {
				t.Fatalf("overwrite: %v", err)
			}
		}, wantDecodes: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			cache := NewRecordCache[string]()
			decoder := &countingDecoder{}

			if err := db.Put(key, []byte("v1")); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if _, err := cache.Get(db, key, decoder.decode); err != nil {
				t.Fatalf("first read: %v", err)
			}

			tc.between(t, db)

			if _, err := cache.Get(db, key, decoder.decode); err != nil {
				t.Fatalf("second read: %v", err)
			}
			if decoder.calls != tc.wantDecodes {
				t.Fatalf("decode calls = %d, want %d", decoder.calls, tc.wantDecodes)
			}
		})
	}
}

func TestRecordCacheIsScopedToItsDatabase(t *testing.T) {
	key := []byte("record:a")
	first, second := openTestDB(t), openTestDB(t)
	cache := NewRecordCache[string]()
	decoder := &countingDecoder{}

	if err := first.Put(key, []byte("first")); err != nil {
		t.Fatalf("seed first: %v", err)
	}
	if err := second.Put(key, []byte("second")); err != nil {
		t.Fatalf("seed second: %v", err)
	}

	if got, err := cache.Get(first, key, decoder.decode); err != nil || got != "first" {
		t.Fatalf("first db read = %q, %v", got, err)
	}
	if got, err := cache.Get(second, key, decoder.decode); err != nil || got != "second" {
		t.Fatalf("second db read = %q, %v; want second", got, err)
	}
}

func TestRecordCacheDoesNotCacheDecodeErrors(t *testing.T) {
	db := openTestDB(t)
	cache := NewRecordCache[string]()
	key := []byte("record:a")
	errCorrupt := errors.New("corrupt")
	calls := 0

	if err := db.Put(key, []byte("v1")); err != nil {
		t.Fatalf("seed: %v", err)
	}

	failing := func([]byte) (string, error) {
		calls++
		return "", errCorrupt
	}
	for range 2 {
		if _, err := cache.Get(db, key, failing); !errors.Is(err, errCorrupt) {
			t.Fatalf("read = %v, want %v", err, errCorrupt)
		}
	}
	if calls != 2 {
		t.Fatalf("decode calls = %d, want 2", calls)
	}
}

func TestRecordCacheSurvivesUnrelatedWrites(t *testing.T) {
	key := []byte("bucket:a")

	tests := []struct {
		name   string
		writes func(db *PebbleDB) error
	}{
		{name: "object writes", writes: func(db *PebbleDB) error {
			for i := 0; i < 50; i++ {
				if err := db.Put([]byte(fmt.Sprintf("meta:a/k%d", i)), []byte("x")); err != nil {
					return err
				}
			}
			return nil
		}},
		{name: "replicated writes", writes: func(db *PebbleDB) error {
			return db.PutSilent([]byte("bucket:b"), []byte("x"))
		}},
		{name: "batched writes", writes: func(db *PebbleDB) error {
			return db.ApplyBatch([]BatchOp{{Key: []byte("meta:a/k"), Value: []byte("x")}, {Key: []byte("bucket:c"), Delete: true}})
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			cache := NewRecordCache[string]()
			decoder := &countingDecoder{}

			if err := db.Put(key, []byte("v1")); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if _, err := cache.Get(db, key, decoder.decode); err != nil {
				t.Fatalf("first read: %v", err)
			}

			if err := db.primary.Load().db.Set(key, []byte("bypassed"), pebble.NoSync); err != nil {
				t.Fatalf("raw set: %v", err)
			}
			if err := tc.writes(db); err != nil {
				t.Fatalf("unrelated writes: %v", err)
			}

			got, err := cache.Get(db, key, decoder.decode)
			if err != nil || got != "v1" {
				t.Fatalf("read after unrelated writes = %q, %v; want the cached v1 without a reread", got, err)
			}
		})
	}
}

func TestRecordCacheEvictsIncrementally(t *testing.T) {
	db := openTestDB(t)
	cache := NewRecordCache[string]()
	decoder := &countingDecoder{}

	for i := 0; i <= recordCacheMaxEntries; i++ {
		key := []byte(fmt.Sprintf("bucket:%d", i))
		if err := db.Put(key, key); err != nil {
			t.Fatalf("seed: %v", err)
		}
		if _, err := cache.Get(db, key, decoder.decode); err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
	}

	cached := 0
	cache.mu.RLock()
	for _, entry := range cache.records {
		if entry.valid {
			cached++
		}
	}
	cache.mu.RUnlock()

	if cached < recordCacheMaxEntries-1 {
		t.Fatalf("cached entries after overflow = %d, want about %d", cached, recordCacheMaxEntries)
	}
}

func TestRecordCacheNeverServesStaleAfterConcurrentWrites(t *testing.T) {
	db := openTestDB(t)
	cache := NewRecordCache[string]()
	key := []byte("bucket:race")
	decode := func(raw []byte) (string, error) { return string(raw), nil }

	if err := db.Put(key, []byte("v0")); err != nil {
		t.Fatalf("seed: %v", err)
	}

	const writes = 300
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := cache.Get(db, key, decode); err != nil {
					t.Errorf("concurrent read: %v", err)
					return
				}
			}
		}()
	}

	for i := 1; i <= writes; i++ {
		if err := db.Put(key, []byte(fmt.Sprintf("v%d", i))); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()

	want := fmt.Sprintf("v%d", writes)
	if got, err := cache.Get(db, key, decode); err != nil || got != want {
		t.Fatalf("read after writes = %q, %v; want %q", got, err, want)
	}
}

func TestRecordCacheRemembersAbsentRecords(t *testing.T) {
	key := []byte("record:missing")

	tests := []struct {
		name  string
		write func(db *PebbleDB) error
		want  string
		found bool
	}{
		{name: "bypassed write stays unseen", write: func(db *PebbleDB) error {
			return db.primary.Load().db.Set(key, []byte("bypassed"), pebble.NoSync)
		}},
		{name: "put is seen", write: func(db *PebbleDB) error { return db.Put(key, []byte("v1")) }, want: "v1", found: true},
		{name: "silent put is seen", write: func(db *PebbleDB) error { return db.PutSilent(key, []byte("v1")) }, want: "v1", found: true},
		{name: "batch put is seen", write: func(db *PebbleDB) error {
			return db.ApplyBatch([]BatchOp{{Key: key, Value: []byte("v1")}})
		}, want: "v1", found: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db := openTestDB(t)
			cache := NewRecordCache[string]()
			decoder := &countingDecoder{}

			if _, err := cache.Get(db, key, decoder.decode); !errors.Is(err, pebble.ErrNotFound) {
				t.Fatalf("first read = %v, want ErrNotFound", err)
			}

			if err := tc.write(db); err != nil {
				t.Fatalf("write: %v", err)
			}

			got, err := cache.Get(db, key, decoder.decode)
			if !tc.found {
				if !errors.Is(err, pebble.ErrNotFound) {
					t.Fatalf("read = %q, %v; want the cached absence", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("read after write = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}
