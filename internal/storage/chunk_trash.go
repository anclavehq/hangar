package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anclavehq/hangar/internal/config"
)

const (
	chunkTrashDirName = ".trash"
	chunkTempPrefix   = ".chunk-"
	chunkTempSuffix   = ".tmp"
)

var (
	processStart = time.Now()
	trashSeq     atomic.Uint64

	unlinkTrashedChunk = os.Remove
)

func chunkTrashDir() string {
	return filepath.Join(config.ChunksPath(), chunkTrashDirName)
}

func TrashChunkIfUnpinned(hash, path string) (bool, error) {
	trashed := filepath.Join(chunkTrashDir(), filepath.Base(path)+"."+strconv.FormatUint(trashSeq.Add(1), 10))

	moved, err := RemoveChunkIfUnpinned(hash, func() error {
		if err := os.Rename(path, trashed); err != nil {
			return fmt.Errorf("move chunk %s to trash: %w", hash, err)
		}
		return nil
	})
	if err != nil || !moved {
		return moved, err
	}

	if err := unlinkTrashedChunk(trashed); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return true, fmt.Errorf("unlink trashed chunk %s: %w", trashed, err)
	}
	return true, nil
}

func EmptyChunkTrash() error {
	return emptyTrashDir(chunkTrashDir())
}

func emptyTrashDir(dir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create chunk trash %s: %w", dir, err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("list chunk trash %s: %w", dir, err)
	}

	var errs []error
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if err := unlinkTrashedChunk(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("unlink trashed chunk %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

func IsChunkTempName(name string) bool {
	return strings.HasPrefix(name, chunkTempPrefix) && strings.HasSuffix(name, chunkTempSuffix)
}

func IsStaleChunkTemp(modTime time.Time, grace time.Duration, now time.Time) bool {
	return modTime.Before(now.Add(-grace)) && modTime.Before(processStart)
}

func SweepStaleChunkTemps(ctx context.Context, grace time.Duration, now time.Time) (int, error) {
	return sweepStaleTemps(ctx, config.ChunksPath(), grace, now)
}

func sweepStaleTemps(ctx context.Context, root string, grace time.Duration, now time.Time) (int, error) {
	removed := 0
	visited := 0

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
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
		if !IsChunkTempName(name) {
			return nil
		}

		info, err := d.Info()
		if err != nil || !IsStaleChunkTemp(info.ModTime(), grace, now) {
			return nil
		}

		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove stale chunk temp %s: %w", path, err)
		}
		removed++
		return nil
	})
	if err != nil {
		return removed, fmt.Errorf("sweep chunk temps under %s: %w", root, err)
	}
	return removed, nil
}
