package database

import (
	"errors"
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
