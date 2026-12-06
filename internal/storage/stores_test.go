package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/config"
)

func setupStoresTest(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	cfg := filepath.Join(tmp, "config.toml")
	contents := fmt.Sprintf(`data_directory = "%s"

[api]
bind_addr = ":0"

[storage]
chunk_size = 1024

[gc]
interval = "24h"
`, tmp)
	if err := os.WriteFile(cfg, []byte(contents), 0644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := os.MkdirAll(config.ChunksPath(), 0755); err != nil {
		t.Fatalf("mkdir chunks: %v", err)
	}
}

func TestLocalMetadataStoreRoundtrip(t *testing.T) {
	setupStoresTest(t)

	s := LocalMetadataStore{}
	if err := s.PutRaw("buck", "obj", []byte("hello")); err != nil {
		t.Fatalf("put: %v", err)
	}

	got, err := s.GetRaw("buck", "obj")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("got %q", got)
	}

	prev, err := s.DeleteRaw("buck", "obj")
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	if string(prev) != "hello" {
		t.Fatalf("prev=%q", prev)
	}

	if _, err := s.GetRaw("buck", "obj"); err != pebble.ErrNotFound {
		t.Fatalf("post-delete get err=%v", err)
	}
}

func TestLocalMetadataStoreList(t *testing.T) {
	setupStoresTest(t)

	s := LocalMetadataStore{}
	_ = s.PutRaw("b", "a", []byte("1"))
	_ = s.PutRaw("b", "b", []byte("2"))
	_ = s.PutRaw("c", "a", []byte("3"))

	var keys []string
	err := s.ListRaw("metadata:b/", "", func(k, _ []byte) bool {
		keys = append(keys, string(k))
		return true
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != 2 {
		t.Fatalf("keys=%v", keys)
	}
}

func TestActiveStoresDefaultLocal(t *testing.T) {
	if _, ok := ActiveMetadataStore().(LocalMetadataStore); !ok {
		t.Fatalf("default metadata not local")
	}
	if _, ok := ActiveChunkStore().(LocalChunkStore); !ok {
		t.Fatalf("default chunk not local")
	}
}

type fakeMetadataStore struct{ LocalMetadataStore }

func TestSetMetadataStoreSwap(t *testing.T) {
	orig := ActiveMetadataStore()
	defer SetMetadataStore(orig)

	SetMetadataStore(fakeMetadataStore{})
	if _, ok := ActiveMetadataStore().(fakeMetadataStore); !ok {
		t.Fatalf("swap failed")
	}
	SetMetadataStore(nil)
	if _, ok := ActiveMetadataStore().(LocalMetadataStore); !ok {
		t.Fatalf("nil reset failed")
	}
}

func TestLocalChunkStoreRoundtrip(t *testing.T) {
	setupStoresTest(t)

	c := LocalChunkStore{}
	hash := "0000000000000000000000000000000000000000000000000000000000000001"

	if err := c.PutRaw(hash, []byte("payload")); err != nil {
		t.Fatalf("put: %v", err)
	}

	ok, err := c.Exists(hash)
	if err != nil || !ok {
		t.Fatalf("exists=%v err=%v", ok, err)
	}

	rc, err := c.OpenRaw(hash)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	buf := make([]byte, 16)
	n, _ := rc.Read(buf)
	_ = rc.Close()
	if string(buf[:n]) != "payload" {
		t.Fatalf("got %q", buf[:n])
	}

	if err := c.Delete(hash); err != nil {
		t.Fatalf("delete: %v", err)
	}
	ok, _ = c.Exists(hash)
	if ok {
		t.Fatalf("still exists")
	}
}

func TestLocalChunkStoreTouchRefreshesModTime(t *testing.T) {
	setupStoresTest(t)

	c := LocalChunkStore{}
	hash := "0000000000000000000000000000000000000000000000000000000000000002"

	present, err := c.Touch(hash)
	if err != nil || present {
		t.Fatalf("touch absent chunk: present=%v err=%v", present, err)
	}

	if err := c.PutRaw(hash, []byte("payload")); err != nil {
		t.Fatalf("put: %v", err)
	}
	path, err := localChunkPath(hash)
	if err != nil {
		t.Fatalf("path: %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("age chunk: %v", err)
	}

	present, err = c.Touch(hash)
	if err != nil || !present {
		t.Fatalf("touch stored chunk: present=%v err=%v", present, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if time.Since(info.ModTime()) > time.Hour {
		t.Fatalf("mtime not refreshed: %v", info.ModTime())
	}
}

func TestForEachLocalChunkHashDedupsShardsAndSkipsHiddenFiles(t *testing.T) {
	setupStoresTest(t)

	c := LocalChunkStore{}
	plain := "1000000000000000000000000000000000000000000000000000000000000001"
	sharded := "2000000000000000000000000000000000000000000000000000000000000002"
	for _, key := range []string{plain, sharded + "_s0", sharded + "_s3"} {
		if err := c.PutRaw(key, []byte("payload")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	hiddenDir := filepath.Join(config.ChunksPath(), ".corrupted")
	if err := os.MkdirAll(hiddenDir, 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hiddenDir, "3000000000000000000000000000000000000000000000000000000000000003"), []byte("x"), 0644); err != nil {
		t.Fatalf("write quarantined: %v", err)
	}

	got := map[string]int{}
	if err := ForEachLocalChunkHash(func(h string) { got[h]++ }); err != nil {
		t.Fatalf("ForEachLocalChunkHash: %v", err)
	}

	want := map[string]int{plain: 1, sharded: 1}
	if len(got) != len(want) {
		t.Fatalf("hashes=%v want=%v", got, want)
	}
	for h, n := range want {
		if got[h] != n {
			t.Errorf("hash %s seen %d times, want %d", h, got[h], n)
		}
	}
}

func TestLocalChunkStoreRejectsInvalidChunkKeys(t *testing.T) {
	setupStoresTest(t)

	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed victim: %v", err)
	}

	tests := []struct {
		name string
		key  string
	}{
		{name: "relative traversal", key: "../../../../../../../../" + outside},
		{name: "short key", key: "ab"},
		{name: "non hex digest", key: "zz" + outside},
		{name: "shard key with traversal", key: "abababababababababababababababababababababababababababababababab_s1/../x"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := LocalChunkStore{}

			if err := s.PutRaw(tc.key, []byte("x")); !errors.Is(err, ErrInvalidChunkID) {
				t.Errorf("PutRaw err=%v want ErrInvalidChunkID", err)
			}
			if _, err := s.OpenRaw(tc.key); !errors.Is(err, ErrInvalidChunkID) {
				t.Errorf("OpenRaw err=%v want ErrInvalidChunkID", err)
			}
			if _, err := s.Exists(tc.key); !errors.Is(err, ErrInvalidChunkID) {
				t.Errorf("Exists err=%v want ErrInvalidChunkID", err)
			}
			if err := s.Delete(tc.key); !errors.Is(err, ErrInvalidChunkID) {
				t.Errorf("Delete err=%v want ErrInvalidChunkID", err)
			}
		})
	}

	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("file outside the chunk directory was touched: %v", err)
	}
}
