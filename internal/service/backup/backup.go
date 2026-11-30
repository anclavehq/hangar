package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/sowahq/hangar/internal/database"
)

const ManifestFile = "manifest.json"

const (
	ManifestVersion       = 2
	singleDirectoryLayout = 1
)

type Manifest struct {
	Version    int       `json:"version"`
	CreatedAt  time.Time `json:"created_at"`
	StoreBytes int64     `json:"store_bytes"`
	ChunkBytes int64     `json:"chunk_bytes"`
	ChunkFiles int64     `json:"chunk_files"`
	Drives     int       `json:"drives,omitempty"`
}

// Layout says where a node keeps its data: the data directory always holds the metadata store
// and secrets; chunks live in ChunksDir, plus one tree per drive of a drive set.
type Layout struct {
	DataDir   string
	ChunksDir string
	Drives    []string
}

func (l Layout) chunksDir() string {
	if l.ChunksDir != "" {
		return l.ChunksDir
	}
	return filepath.Join(l.DataDir, "chunks")
}

const (
	drivesDir     = "drives"
	driveDataDirs = "chunks"
	driveSysDir   = ".hangar"
)

var ErrDriveCountMismatch = errors.New("backup and configuration list a different number of drives")

var (
	ErrBackupExists    = errors.New("backup destination already exists")
	ErrRestoreOccupied = errors.New("restore destination is not empty")
	ErrInvalidBackup   = errors.New("invalid backup directory")
)

const (
	secretsDir                 = "secrets"
	secretsDirMode fs.FileMode = 0o700
)

func Create(layout Layout, outDir string) (m *Manifest, err error) {
	dataDir := layout.DataDir
	if dataDir == "" || outDir == "" {
		return nil, fmt.Errorf("dataDir and outDir are required")
	}

	if _, err := os.Stat(outDir); err == nil {
		return nil, ErrBackupExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("stat outDir: %w", err)
	}

	storeSrc := filepath.Join(dataDir, "store")
	chunksSrc := layout.chunksDir()

	if _, err := os.Stat(storeSrc); err != nil {
		return nil, fmt.Errorf("source store missing: %w", err)
	}
	for _, drive := range layout.Drives {
		if _, err := os.Stat(filepath.Join(drive, driveSysDir)); err != nil {
			return nil, fmt.Errorf("drive %s is not available: %w", drive, err)
		}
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

	for i, drive := range layout.Drives {
		files, bytes, err := copyDrive(drive, filepath.Join(outDir, drivesDir, strconv.Itoa(i)))
		if err != nil {
			return nil, fmt.Errorf("copy drive %s: %w", drive, err)
		}
		chunkFiles += files
		chunkBytes += bytes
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
		Drives:     len(layout.Drives),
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

func copyDrive(src, dst string) (int64, int64, error) {
	files, bytes, err := copyTree(filepath.Join(src, driveDataDirs), filepath.Join(dst, driveDataDirs))
	if err != nil {
		return 0, 0, err
	}
	if _, _, err := copyTree(filepath.Join(src, driveSysDir), filepath.Join(dst, driveSysDir)); err != nil {
		return 0, 0, err
	}
	return files, bytes, nil
}

func Restore(inDir string, layout Layout) (m *Manifest, err error) {
	dataDir := layout.DataDir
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

	if m.Drives != len(layout.Drives) {
		return nil, fmt.Errorf("%w: the backup holds %d drives, the configuration lists %d", ErrDriveCountMismatch, m.Drives, len(layout.Drives))
	}

	if err := ensureEmpty(dataDir, "store", "chunks", secretsDir); err != nil {
		return nil, err
	}
	if err := ensureEmpty(layout.chunksDir()); err != nil {
		return nil, err
	}
	for _, drive := range layout.Drives {
		if err := ensureEmpty(drive, driveDataDirs, driveSysDir); err != nil {
			return nil, err
		}
	}

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir data: %w", err)
	}

	storeDst := filepath.Join(dataDir, "store")
	chunksDst := layout.chunksDir()
	secretsDst := filepath.Join(dataDir, secretsDir)

	defer func() {
		if err != nil {
			_ = os.RemoveAll(storeDst)
			_ = os.RemoveAll(chunksDst)
			_ = os.RemoveAll(secretsDst)
			for _, drive := range layout.Drives {
				_ = os.RemoveAll(filepath.Join(drive, driveDataDirs))
				_ = os.RemoveAll(filepath.Join(drive, driveSysDir))
			}
		}
	}()

	if _, _, err := copyTree(storeSrc, storeDst); err != nil {
		return nil, fmt.Errorf("restore store: %w", err)
	}

	if _, _, err := copyTree(chunksSrc, chunksDst); err != nil {
		return nil, fmt.Errorf("restore chunks: %w", err)
	}

	for i, drive := range layout.Drives {
		if err := os.MkdirAll(drive, 0o755); err != nil {
			return nil, fmt.Errorf("create drive %s: %w", drive, err)
		}
		if _, _, err := copyDrive(filepath.Join(inDir, drivesDir, strconv.Itoa(i)), drive); err != nil {
			return nil, fmt.Errorf("restore drive %s: %w", drive, err)
		}
	}

	if err := copySecrets(filepath.Join(inDir, secretsDir), secretsDst); err != nil {
		return nil, fmt.Errorf("restore secrets: %w", err)
	}

	if err := syncDir(dataDir); err != nil {
		return nil, fmt.Errorf("sync data dir: %w", err)
	}

	return m, nil
}

// ensureEmpty refuses a restore over existing data: dir must not hold any of the names given,
// or anything at all when none are given.
func ensureEmpty(dir string, names ...string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat %s: %w", dir, err)
	}

	for _, e := range entries {
		if len(names) == 0 || slices.Contains(names, e.Name()) {
			return fmt.Errorf("%w: %s holds %s", ErrRestoreOccupied, dir, e.Name())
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

	if m.Version != ManifestVersion && m.Version != singleDirectoryLayout {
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
