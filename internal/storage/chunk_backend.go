package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	dbutils "github.com/anclavehq/hangar/pkg/database"
	"github.com/anclavehq/hangar/pkg/sysinfo"
)

var ErrChunkNotRepairable = errors.New("chunk has no redundancy to repair from")

// ChunkEntry is one stored chunk as a walk over the node's disks finds it. A leftover temporary
// file is reported with TempPath set and no ID.
type ChunkEntry struct {
	ID       string
	Key      string
	Size     int64
	ModTime  time.Time
	TempPath string

	pieces int
	kind   pieceKind
	legacy bool
}

// ChunkHealth is the outcome of reading back every stored piece of a chunk.
type ChunkHealth struct {
	Bytes       int64
	Damaged     bool
	Recoverable bool
	Missing     []int
	Corrupt     []int
}

type DriveStatus struct {
	Index      int    `json:"index"`
	Path       string `json:"path"`
	ID         string `json:"id,omitempty"`
	State      string `json:"state"`
	FreeBytes  int64  `json:"free_bytes"`
	TotalBytes int64  `json:"total_bytes"`
	LastError  string `json:"last_error,omitempty"`
}

// ChunkBackend is the chunk storage on this node's own disks: a single directory, or a drive set
// that erasure-codes chunks across several drives. Maintenance (GC, scrub, heal, backup) goes
// through it instead of walking a chunks directory.
type ChunkBackend interface {
	ChunkStore
	Walk(ctx context.Context, fn func(ChunkEntry) error) error
	Verify(ctx context.Context, id string) (ChunkHealth, error)
	Repair(ctx context.Context, id string) (int, error)
	Quarantine(id string) error
	TrashIfUnpinned(key string) (bool, error)
	EmptyTrash() error
	SweepTemps(ctx context.Context, grace time.Duration, now time.Time) (int, error)
	Drives() []DriveStatus
}

var (
	backendMu sync.RWMutex
	backend   ChunkBackend = LocalChunkStore{}
)

func ActiveChunkBackend() ChunkBackend {
	backendMu.RLock()
	defer backendMu.RUnlock()
	return backend
}

// SetChunkBackend installs the node-local chunk storage; nil restores the single directory.
func SetChunkBackend(b ChunkBackend) {
	backendMu.Lock()
	defer backendMu.Unlock()
	if b == nil {
		backend = LocalChunkStore{}
		return
	}
	backend = b
}

const quarantineDirName = ".corrupted"

func (LocalChunkStore) Walk(ctx context.Context, fn func(ChunkEntry) error) error {
	root := config.ChunksPath()
	visited := 0

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == root {
				return fs.SkipDir
			}
			return err
		}

		visited++
		if visited%liveScanCtxEvery == 0 && ctx.Err() != nil {
			return ctx.Err()
		}

		name := d.Name()
		if d.IsDir() {
			if path != root && strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			return nil
		}

		info, statErr := d.Info()
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("stat %s: %w", path, statErr)
		}

		if strings.HasPrefix(name, ".") {
			return fn(ChunkEntry{TempPath: path, Size: info.Size(), ModTime: info.ModTime()})
		}

		id := dbutils.GetChunkHashFromPath(path, root)
		if id == "" {
			return nil
		}
		return fn(ChunkEntry{ID: id, Key: name, Size: info.Size(), ModTime: info.ModTime()})
	})
	if err != nil {
		return fmt.Errorf("walk chunks under %s: %w", root, err)
	}
	return nil
}

func (LocalChunkStore) Verify(_ context.Context, id string) (ChunkHealth, error) {
	path, err := localChunkPath(id)
	if err != nil {
		return ChunkHealth{}, err
	}

	file, err := os.Open(path)
	if err != nil {
		return ChunkHealth{}, fmt.Errorf("open chunk %s: %w", id, err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return ChunkHealth{}, fmt.Errorf("stat chunk %s: %w", id, err)
	}

	valid, err := VerifyStoredChunkStream(id, file)
	if errors.Is(err, ErrChunkNotStreamable) {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return ChunkHealth{}, fmt.Errorf("read chunk %s: %w", id, readErr)
		}
		valid, err = VerifyStoredChunk(id, data), nil
	}
	if err != nil {
		return ChunkHealth{}, fmt.Errorf("verify chunk %s: %w", id, err)
	}

	return ChunkHealth{Bytes: info.Size(), Damaged: !valid}, nil
}

func (LocalChunkStore) Repair(context.Context, string) (int, error) {
	return 0, ErrChunkNotRepairable
}

func (LocalChunkStore) Quarantine(id string) error {
	path, err := localChunkPath(id)
	if err != nil {
		return err
	}
	return quarantineFile(path, filepath.Join(config.ChunksPath(), quarantineDirName))
}

func quarantineFile(path, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create quarantine %s: %w", dir, err)
	}

	if err := os.Rename(path, filepath.Join(dir, filepath.Base(path))); err != nil {
		return fmt.Errorf("move %s to quarantine: %w", path, err)
	}
	return nil
}

func (LocalChunkStore) TrashIfUnpinned(key string) (bool, error) {
	path, err := localChunkPath(key)
	if err != nil {
		return false, err
	}

	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat chunk %s: %w", key, err)
	}

	removed, err := TrashChunkIfUnpinned(dbutils.GetChunkHashFromPath(path, filepath.Dir(path)), path)
	if removed {
		diskspace.AddUsage(-info.Size())
	}
	return removed, err
}

func (LocalChunkStore) EmptyTrash() error {
	return EmptyChunkTrash()
}

func (LocalChunkStore) SweepTemps(ctx context.Context, grace time.Duration, now time.Time) (int, error) {
	return SweepStaleChunkTemps(ctx, grace, now)
}

func (LocalChunkStore) Drives() []DriveStatus {
	root := config.ChunksPath()
	state := "online"
	if _, err := os.Stat(root); err != nil {
		state = "offline"
	}

	return []DriveStatus{{
		Path:       filepath.Dir(root),
		State:      state,
		FreeBytes:  sysinfo.DiskFreeBytes(root),
		TotalBytes: sysinfo.DiskTotalBytes(root),
	}}
}
