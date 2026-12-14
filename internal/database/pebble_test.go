package database

import (
	"bytes"
	"math"
	"testing"

	"github.com/cockroachdb/pebble"
)

func TestNewPebbleDBWithSync(t *testing.T) {
	tests := []struct {
		name     string
		sync     bool
		wantOpts *pebble.WriteOptions
	}{
		{"sync writes use pebble.Sync", true, pebble.Sync},
		{"async writes use pebble.NoSync", false, pebble.NoSync},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, err := NewPebbleDBWithSync(t.TempDir(), tc.sync)
			if err != nil {
				t.Fatalf("NewPebbleDBWithSync: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })

			if db.writeOpts != tc.wantOpts {
				t.Errorf("writeOpts: got=%v want=%v", db.writeOpts, tc.wantOpts)
			}

			if err := db.Put([]byte("k"), []byte("v")); err != nil {
				t.Fatalf("Put: %v", err)
			}
			got, err := db.Get([]byte("k"))
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if !bytes.Equal(got, []byte("v")) {
				t.Errorf("Get: got=%q want=%q", got, "v")
			}
			if err := db.Delete([]byte("k")); err != nil {
				t.Fatalf("Delete: %v", err)
			}
		})
	}
}

func TestKeyUpperBound(t *testing.T) {
	tests := []struct {
		name   string
		prefix []byte
		want   []byte
	}{
		{
			name:   "ascii prefix increments last byte",
			prefix: []byte("metadata:"),
			want:   []byte("metadata;"),
		},
		{
			name:   "trailing 0xff carries over",
			prefix: []byte{'a', 0xff},
			want:   []byte{'b'},
		},
		{
			name:   "multiple trailing 0xff carry over",
			prefix: []byte{'a', 0xff, 0xff},
			want:   []byte{'b'},
		},
		{
			name:   "all 0xff yields nil (no upper bound)",
			prefix: []byte{0xff, 0xff},
			want:   nil,
		},
		{
			name:   "empty prefix yields nil",
			prefix: []byte{},
			want:   nil,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := keyUpperBound(tc.prefix)
			if !bytes.Equal(got, tc.want) {
				t.Errorf("got=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestNewIteratorWithPrefixBounded(t *testing.T) {
	db, err := NewPebbleDB(t.TempDir())
	if err != nil {
		t.Fatalf("NewPebbleDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	seed := map[string]string{
		"bucket:alpha":   "1",
		"bucket:beta":    "2",
		"chunkref:aaa":   "3",
		"metadata:b/obj": "4",
	}
	for k, v := range seed {
		if err := db.Put([]byte(k), []byte(v)); err != nil {
			t.Fatalf("Put %s: %v", k, err)
		}
	}

	tests := []struct {
		name   string
		prefix string
		want   []string
	}{
		{"bucket prefix stops before chunkref", "bucket:", []string{"bucket:alpha", "bucket:beta"}},
		{"chunkref prefix isolates chunkref keys", "chunkref:", []string{"chunkref:aaa"}},
		{"metadata prefix isolates metadata keys", "metadata:", []string{"metadata:b/obj"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			iter, err := db.NewIteratorWithPrefix([]byte(tc.prefix))
			if err != nil {
				t.Fatalf("NewIteratorWithPrefix: %v", err)
			}
			defer iter.Close()

			var got []string
			for iter.First(); iter.Valid(); iter.Next() {
				got = append(got, string(iter.Key()))
			}
			if len(got) != len(tc.want) {
				t.Fatalf("count: got=%d %v want=%d %v", len(got), got, len(tc.want), tc.want)
			}
			for i, k := range tc.want {
				if got[i] != k {
					t.Errorf("[%d] got=%s want=%s", i, got[i], k)
				}
			}
		})
	}
}

func TestBlockCacheSize(t *testing.T) {
	tests := []struct {
		name        string
		memoryLimit int64
		want        int64
	}{
		{name: "unlimited", memoryLimit: math.MaxInt64, want: maxBlockCacheBytes},
		{name: "unset", memoryLimit: 0, want: maxBlockCacheBytes},
		{name: "2 GiB container soft limit", memoryLimit: 1536 << 20, want: (1536 << 20) / 100},
		{name: "tiny limit floors", memoryLimit: 128 << 20, want: minBlockCacheBytes},
		{name: "large limit caps", memoryLimit: 64 << 30, want: maxBlockCacheBytes},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := blockCacheSize(tc.memoryLimit); got != tc.want {
				t.Fatalf("blockCacheSize(%d) = %d, want %d", tc.memoryLimit, got, tc.want)
			}
		})
	}
}

func TestMemTableSize(t *testing.T) {
	tests := []struct {
		name        string
		memoryLimit int64
		copies      int
		want        uint64
	}{
		{name: "unlimited", memoryLimit: math.MaxInt64, copies: 1, want: maxMemTableBytes},
		{name: "unset", memoryLimit: 0, copies: 1, want: maxMemTableBytes},
		{name: "unlimited mirror keeps the cap per copy", memoryLimit: math.MaxInt64, copies: 3, want: maxMemTableBytes},
		{name: "512 MiB limit reaches the cap", memoryLimit: 512 << 20, copies: 1, want: maxMemTableBytes},
		{name: "512 MiB container soft limit", memoryLimit: 384 << 20, copies: 1, want: 24 << 20},
		{name: "mirror splits the limit between copies", memoryLimit: 384 << 20, copies: 3, want: 8 << 20},
		{name: "tiny limit floors", memoryLimit: 32 << 20, copies: 1, want: minMemTableBytes},
		{name: "large limit caps", memoryLimit: 64 << 30, copies: 1, want: maxMemTableBytes},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := memTableSize(tc.memoryLimit, tc.copies); got != tc.want {
				t.Fatalf("memTableSize(%d, %d) = %d, want %d", tc.memoryLimit, tc.copies, got, tc.want)
			}
		})
	}
}

func TestCheckpointHoldsUnsyncedWrites(t *testing.T) {
	tests := []struct {
		name string
		sync bool
	}{
		{"sync writes", true},
		{"async writes", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, err := NewPebbleDBWithSync(t.TempDir(), tc.sync)
			if err != nil {
				t.Fatalf("NewPebbleDBWithSync: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })

			if err := db.Put([]byte("k"), []byte("v")); err != nil {
				t.Fatalf("Put: %v", err)
			}

			dir := t.TempDir() + "/cp"
			if err := db.Checkpoint(dir); err != nil {
				t.Fatalf("Checkpoint: %v", err)
			}

			restored, err := NewPebbleDBWithSync(dir, false)
			if err != nil {
				t.Fatalf("open checkpoint: %v", err)
			}
			defer restored.Close()

			if got, err := restored.Get([]byte("k")); err != nil || string(got) != "v" {
				t.Fatalf("checkpoint holds %q (%v), want %q", got, err, "v")
			}
		})
	}
}
