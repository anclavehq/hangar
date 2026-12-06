package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const stagingPattern = ".backup-cluster-"

// ClusterCut names the cluster backup a node backup belongs to.
type ClusterCut struct {
	ID   string `json:"id"`
	Node string `json:"node"`
}

// NodeWriter backs up a running cluster node. It stages the backup under the data directory, where
// chunks can be hard-linked, then copies it out.
type NodeWriter struct {
	Layout Layout
	Store  func() *database.PebbleDB
}

func (w NodeWriter) Stage() (staging string, err error) {
	store := w.Store()
	if store == nil {
		return "", errors.New("the metadata store is closed")
	}
	staging, err = os.MkdirTemp(w.Layout.DataDir, stagingPattern)
	if err != nil {
		return "", fmt.Errorf("create the backup staging directory: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(staging)
		}
	}()

	if err := store.Checkpoint(filepath.Join(staging, "store")); err != nil {
		return "", fmt.Errorf("checkpoint the metadata store: %w", err)
	}
	if err := linkTree(w.Layout.chunksDir(), filepath.Join(staging, "chunks")); err != nil {
		return "", fmt.Errorf("link chunks: %w", err)
	}
	if err := copySecrets(w.Layout.secretsSource(), filepath.Join(staging, secretsDir)); err != nil {
		return "", fmt.Errorf("copy secrets: %w", err)
	}
	return staging, nil
}

func (w NodeWriter) Write(staging, outDir, cut, node string) (report *rpc.BackupReport, err error) {
	defer w.Discard(staging)

	if _, err := os.Stat(outDir); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrBackupExists, outDir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("stat %s: %w", outDir, err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", outDir, err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(outDir)
		}
	}()

	storeDst := filepath.Join(outDir, "store")
	if _, _, err := copyTree(filepath.Join(staging, "store"), storeDst); err != nil {
		return nil, fmt.Errorf("copy the metadata store: %w", err)
	}
	chunkFiles, chunkBytes, err := copyTree(filepath.Join(staging, "chunks"), filepath.Join(outDir, "chunks"))
	if err != nil {
		return nil, fmt.Errorf("copy chunks: %w", err)
	}
	if err := copySecrets(filepath.Join(staging, secretsDir), filepath.Join(outDir, secretsDir)); err != nil {
		return nil, fmt.Errorf("copy secrets: %w", err)
	}
	storeBytes, err := dirSize(storeDst)
	if err != nil {
		return nil, fmt.Errorf("size store: %w", err)
	}

	m := &Manifest{
		Version:    ManifestVersion,
		CreatedAt:  time.Now().UTC(),
		StoreBytes: storeBytes,
		ChunkBytes: chunkBytes,
		ChunkFiles: chunkFiles,
		Cluster:    &ClusterCut{ID: cut, Node: node},
	}
	if err := writeManifest(outDir, m); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}
	return &rpc.BackupReport{Dir: outDir, StoreBytes: storeBytes, ChunkBytes: chunkBytes, ChunkFiles: chunkFiles}, nil
}

func (w NodeWriter) Discard(staging string) {
	_ = os.RemoveAll(staging)
}

// DiscardStaged removes the staging directories a node left behind when it stopped during a
// cluster backup.
func DiscardStaged(dataDir string) error {
	leftovers, err := filepath.Glob(filepath.Join(dataDir, stagingPattern+"*"))
	if err != nil {
		return err
	}
	for _, dir := range leftovers {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove the backup staging directory %s: %w", dir, err)
		}
	}
	return nil
}

// linkTree hard-links every stored chunk under src into dst. A chunk deleted afterwards keeps its
// content in dst; files being written, whose names start with a dot, are left out.
func linkTree(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if err := os.Link(path, target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
	return err
}
