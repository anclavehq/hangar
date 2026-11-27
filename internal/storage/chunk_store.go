package storage

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/diskspace"
	dbutils "github.com/sowahq/hangar/pkg/database"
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
	return f, nil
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
	root := config.ChunksPath()
	seen := make(map[string]struct{})

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == root {
				return fs.SkipDir
			}
			return err
		}

		if strings.HasPrefix(d.Name(), ".") && path != root {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}

		hash := dbutils.GetChunkHashFromPath(path, root)
		if hash == "" {
			return nil
		}
		if _, ok := seen[hash]; ok {
			return nil
		}
		seen[hash] = struct{}{}
		fn(hash)
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk local chunks %s: %w", root, err)
	}
	return nil
}
