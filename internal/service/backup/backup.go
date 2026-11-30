package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/sowahq/hangar/internal/database"
)

const ManifestFile = "manifest.json"

const ManifestVersion = 1

type Manifest struct {
	Version    int       `json:"version"`
	CreatedAt  time.Time `json:"created_at"`
	StoreBytes int64     `json:"store_bytes"`
	ChunkBytes int64     `json:"chunk_bytes"`
	ChunkFiles int64     `json:"chunk_files"`
}

var (
	ErrBackupExists    = errors.New("backup destination already exists")
	ErrRestoreOccupied = errors.New("restore destination is not empty")
	ErrInvalidBackup   = errors.New("invalid backup directory")
)

const (
	secretsDir                 = "secrets"
	secretsDirMode fs.FileMode = 0o700
)

func Create(dataDir, outDir string) (m *Manifest, err error) {
	if dataDir == "" || outDir == "" {
		return nil, fmt.Errorf("dataDir and outDir are required")
	}

	if _, err := os.Stat(outDir); err == nil {
		return nil, ErrBackupExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("stat outDir: %w", err)
	}

	storeSrc := filepath.Join(dataDir, "store")
	chunksSrc := filepath.Join(dataDir, "chunks")

	if _, err := os.Stat(storeSrc); err != nil {
		return nil, fmt.Errorf("source store missing: %w", err)
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir out: %w", err)
	}

	defer func() {
		if err != nil {
			_ = os.RemoveAll(outDir)
		}
	}()

	storeDst := filepath.Join(outDir, "store")
	if err := checkpointStore(dataDir, storeSrc, storeDst); err != nil {
		return nil, err
	}

	chunksDst := filepath.Join(outDir, "chunks")
	chunkFiles, chunkBytes, err := copyTree(chunksSrc, chunksDst)
	if err != nil {
		return nil, fmt.Errorf("copy chunks: %w", err)
	}

	if err := copySecrets(filepath.Join(dataDir, secretsDir), filepath.Join(outDir, secretsDir)); err != nil {
		return nil, fmt.Errorf("copy secrets: %w", err)
	}

	storeBytes, err := dirSize(storeDst)
	if err != nil {
		return nil, fmt.Errorf("size store: %w", err)
	}

	m = &Manifest{
		Version:    ManifestVersion,
		CreatedAt:  time.Now().UTC(),
		StoreBytes: storeBytes,
		ChunkBytes: chunkBytes,
		ChunkFiles: chunkFiles,
	}

	if err := writeManifest(outDir, m); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}

	return m, nil
}

func checkpointStore(dataDir, storeSrc, storeDst string) error {
	staging, err := os.MkdirTemp(dataDir, ".backup-checkpoint-")
	if err != nil {
		return fmt.Errorf("create checkpoint staging dir: %w", err)
	}
	defer os.RemoveAll(staging)

	db, err := database.NewPebbleDB(storeSrc)
	if err != nil {
		return fmt.Errorf("open source store (is the server stopped?): %w", err)
	}

	checkpoint := filepath.Join(staging, "store")
	if err := db.Checkpoint(checkpoint); err != nil {
		_ = db.Close()
		return fmt.Errorf("pebble checkpoint: %w", err)
	}

	if err := db.Close(); err != nil {
		return fmt.Errorf("close source store: %w", err)
	}

	if _, _, err := copyTree(checkpoint, storeDst); err != nil {
		return fmt.Errorf("copy store checkpoint: %w", err)
	}

	return nil
}

func Restore(inDir, dataDir string) (m *Manifest, err error) {
	if inDir == "" || dataDir == "" {
		return nil, fmt.Errorf("inDir and dataDir are required")
	}

	m, err = readManifest(inDir)
	if err != nil {
		return nil, err
	}

	storeSrc := filepath.Join(inDir, "store")
	chunksSrc := filepath.Join(inDir, "chunks")

	if _, err := os.Stat(storeSrc); err != nil {
		return nil, fmt.Errorf("%w: missing store/", ErrInvalidBackup)
	}

	if err := ensureEmpty(dataDir); err != nil {
		return nil, err
	}

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir data: %w", err)
	}

	storeDst := filepath.Join(dataDir, "store")
	chunksDst := filepath.Join(dataDir, "chunks")
	secretsDst := filepath.Join(dataDir, secretsDir)

	defer func() {
		if err != nil {
			_ = os.RemoveAll(storeDst)
			_ = os.RemoveAll(chunksDst)
			_ = os.RemoveAll(secretsDst)
		}
	}()

	if _, _, err := copyTree(storeSrc, storeDst); err != nil {
		return nil, fmt.Errorf("restore store: %w", err)
	}

	if _, _, err := copyTree(chunksSrc, chunksDst); err != nil {
		return nil, fmt.Errorf("restore chunks: %w", err)
	}

	if err := copySecrets(filepath.Join(inDir, secretsDir), secretsDst); err != nil {
		return nil, fmt.Errorf("restore secrets: %w", err)
	}

	if err := syncDir(dataDir); err != nil {
		return nil, fmt.Errorf("sync data dir: %w", err)
	}

	return m, nil
}

func ensureEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat dataDir: %w", err)
	}

	for _, e := range entries {
		name := e.Name()
		if name == "store" || name == "chunks" {
			return ErrRestoreOccupied
		}
	}
	return nil
}

func writeManifest(dir string, m *Manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}

	tmp := filepath.Join(dir, ManifestFile+".tmp")
	if err := writeFileSync(tmp, data); err != nil {
		return err
	}

	if err := os.Rename(tmp, filepath.Join(dir, ManifestFile)); err != nil {
		return fmt.Errorf("rename manifest: %w", err)
	}

	return syncDir(dir)
}

func writeFileSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync %s: %w", path, err)
	}

	return f.Close()
}

func readManifest(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: missing %s", ErrInvalidBackup, ManifestFile)
		}
		return nil, fmt.Errorf("read manifest: %w", err)
	}

	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidBackup, err)
	}

	if m.Version != ManifestVersion {
		return nil, fmt.Errorf("%w: unsupported manifest version %d", ErrInvalidBackup, m.Version)
	}
	return &m, nil
}

func copyTree(src, dst string) (int64, int64, error) {
	if _, err := os.Stat(src); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return 0, 0, err
		}
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return 0, 0, err
		}
		return 0, 0, syncDir(filepath.Dir(dst))
	}

	var files, bytes int64
	dirs := []string{filepath.Dir(dst)}

	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)

		if d.IsDir() {
			dirs = append(dirs, target)
			return os.MkdirAll(target, 0o755)
		}

		if !d.Type().IsRegular() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		if err := copyFile(path, target, info.Mode()); err != nil {
			return err
		}

		files++
		bytes += info.Size()
		return nil
	})
	if err != nil {
		return files, bytes, err
	}

	for _, dir := range dirs {
		if err := syncDir(dir); err != nil {
			return files, bytes, err
		}
	}

	return files, bytes, nil
}

func copySecrets(src, dst string) error {
	if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if _, _, err := copyTree(src, dst); err != nil {
		return err
	}
	return os.Chmod(dst, secretsDirMode)
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return fmt.Errorf("create %s: %w", dst, err)
	}

	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("copy %s: %w", src, err)
	}

	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fmt.Errorf("sync %s: %w", dst, err)
	}

	return out.Close()
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open dir %s: %w", dir, err)
	}

	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync dir %s: %w", dir, err)
	}

	return f.Close()
}

func dirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}
