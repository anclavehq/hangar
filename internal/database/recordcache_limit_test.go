package database

import (
	"errors"
	"strings"
	"testing"

	"github.com/cockroachdb/pebble"
)

func TestRecordCacheDoesNotKeepLongKeys(t *testing.T) {
	db, err := NewPebbleDB(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cache := NewRecordCache[string]()
	decode := func(raw []byte) (string, error) { return string(raw), nil }

	long := []byte(strings.Repeat("k", recordCacheMaxKeyBytes+1))
	if _, err := cache.Get(db, long, decode); !errors.Is(err, pebble.ErrNotFound) {
		t.Fatalf("absent long key: %v", err)
	}
	if err := db.Put(long, []byte("value")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if got, err := cache.Get(db, long, decode); err != nil || got != "value" {
		t.Fatalf("long key = %q, %v", got, err)
	}
	if got := len(cache.records); got != 0 {
		t.Fatalf("cache keeps %d long keys", got)
	}

	if _, err := cache.Get(db, []byte("short"), decode); !errors.Is(err, pebble.ErrNotFound) {
		t.Fatalf("absent short key: %v", err)
	}
	if got := len(cache.records); got != 1 {
		t.Fatalf("cache holds %d entries, want the short key", got)
	}
}
