package object

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/gc"
	"github.com/anclavehq/hangar/internal/storage"
)

func chunkedBody(seed string) []byte {
	return bytes.Repeat([]byte(seed), storage.InlineMaxBytes/len(seed)+1)
}

func ageAllChunks(t *testing.T) {
	t.Helper()
	old := time.Now().Add(-48 * time.Hour)
	err := filepath.WalkDir(config.ChunksPath(), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return os.Chtimes(path, old, old)
	})
	if err != nil {
		t.Fatalf("age chunks: %v", err)
	}
}

func ageInlineOrphanMarks(t *testing.T) {
	t.Helper()

	db := database.LocalStore()
	it, err := db.NewIteratorWithPrefix([]byte("inlineorphan:"))
	if err != nil {
		t.Fatalf("iterate inline orphan marks: %v", err)
	}

	var keys [][]byte
	for it.First(); it.Valid(); it.Next() {
		keys = append(keys, bytes.Clone(it.Key()))
	}
	it.Close()

	for _, key := range keys {
		if err := db.Put(key, []byte("0")); err != nil {
			t.Fatalf("age inline orphan mark: %v", err)
		}
	}
}

func collectGarbage(t *testing.T) *gc.GCStats {
	t.Helper()
	ageAllChunks(t)
	stats, err := gc.RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}

	if stats.OrphanInline == stats.DeletedInline {
		return stats
	}

	ageInlineOrphanMarks(t)
	again, err := gc.RunGarbageCollection(context.Background(), false)
	if err != nil {
		t.Fatalf("RunGarbageCollection after grace: %v", err)
	}
	stats.DeletedInline += again.DeletedInline
	stats.FreedSpace += again.FreedSpace
	return stats
}

func chunkFileExists(t *testing.T, hash string) bool {
	t.Helper()
	_, err := os.Stat(config.ChunkHashToPath(hash))
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatalf("stat chunk %s: %v", hash, err)
	return false
}

func readObject(t *testing.T, bucketName, key string) []byte {
	t.Helper()
	got, err := GetObject(&GetObjectRequest{Bucket: bucketName, Key: key})
	if err != nil {
		t.Fatalf("GetObject %s/%s: %v", bucketName, key, err)
	}
	data, err := io.ReadAll(got.Reader)
	if err != nil {
		t.Fatalf("read %s/%s: %v", bucketName, key, err)
	}
	return data
}
