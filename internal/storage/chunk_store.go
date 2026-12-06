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

func (LocalChunkStore) Touch(hash string) (bool, error) {
	path, err := localChunkPath(hash)
	if err != nil {
		return false, err
	}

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
