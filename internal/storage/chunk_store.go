package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/service/diskspace"
)

var ErrDatabaseClosed = errors.New("database not initialized")

var ErrChunkNotFound = errors.New("chunk not found")

type ChunkStore interface {
	PutRaw(hash string, payload []byte) error
	OpenRaw(hash string) (io.ReadCloser, error)
	Exists(hash string) (bool, error)
	Delete(hash string) error
}

type LocalChunkStore struct{}

func (LocalChunkStore) PutRaw(hash string, payload []byte) error {
	dirs := dirSyncSet{}
	if err := putLocalChunk(hash, payload, dirs); err != nil {
		return err
	}
	return dirs.sync()
}

func (LocalChunkStore) OpenRaw(hash string) (io.ReadCloser, error) {
	path, err := localChunkPath(hash)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrChunkNotFound
		}
		return nil, err
	}
	return readAhead(f), nil
}

func (LocalChunkStore) Exists(hash string) (bool, error) {
	path, err := localChunkPath(hash)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// touchVerifyAge bounds the cost of verifying on touch: a copy is read back at most once per
// period, however often writers deduplicate against it.
const touchVerifyAge = 24 * time.Hour

// Touch refreshes the mtime of a copy a writer deduplicated against without reading it. A copy
// untouched for touchVerifyAge is verified first, and a damaged one is quarantined and reported
// absent, so the writer restores its quorum from a sound copy.
func (store LocalChunkStore) Touch(hash string) (bool, error) {
	path, err := localChunkPath(hash)
	if err != nil {
		return false, err
	}

	sound, err := store.soundAfterIdle(hash, path)
	if err != nil || !sound {
		return false, err
	}

	MarkChunkTouched(hash)
	now := time.Now()
	err = os.Chtimes(path, now, now)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, fmt.Errorf("touch chunk %s: %w", hash, err)
}

func (store LocalChunkStore) soundAfterIdle(hash, path string) (bool, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat chunk %s: %w", hash, err)
	}
	if time.Since(info.ModTime()) < touchVerifyAge {
		return true, nil
	}
	if _, _, err := ParseChunkID(hash); err != nil {
		return true, nil
	}

	health, err := store.Verify(context.Background(), hash)
	if err != nil {
		return false, err
	}
	if !health.Damaged {
		return true, nil
	}
	if err := store.Quarantine(hash); err != nil {
		return false, err
	}
	return false, nil
}

func (LocalChunkStore) Delete(hash string) error {
	path, err := localChunkPath(hash)
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat chunk %s: %w", hash, err)
	}

	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	diskspace.AddUsage(-info.Size())
	return nil
}

var (
	chunkMu    sync.RWMutex
	chunkStore ChunkStore = LocalChunkStore{}
)

func ActiveChunkStore() ChunkStore {
	chunkMu.RLock()
	defer chunkMu.RUnlock()
	return chunkStore
}

func SetChunkStore(s ChunkStore) {
	chunkMu.Lock()
	defer chunkMu.Unlock()
	if s == nil {
		chunkStore = LocalChunkStore{}
		return
	}
	chunkStore = s
}

func ForEachLocalChunkHash(fn func(hash string)) error {
	seen := make(map[string]struct{})

	return ActiveChunkBackend().Walk(context.Background(), func(entry ChunkEntry) error {
		if entry.TempPath != "" {
			return nil
		}
		if _, ok := seen[entry.ID]; ok {
			return nil
		}
		seen[entry.ID] = struct{}{}
		fn(entry.ID)
		return nil
	})
}
