package driveset

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	SystemDirName = ".hangar"
	FormatFile    = "format.json"
	metaDirName   = "meta"

	formatVersion = 1
	idBytes       = 16
)

var ignoredEntries = map[string]bool{"lost+found": true, ".DS_Store": true}

// Format is the identity a drive carries in <drive>/.hangar/format.json. Drives lists the drive
// id expected at every index of the set; Generation grows each time a member is replaced, so the
// highest generation found on the drives is the authoritative membership.
type Format struct {
	Version    int      `json:"version"`
	SetID      string   `json:"set_id"`
	DriveID    string   `json:"drive_id"`
	Index      int      `json:"index"`
	Data       int      `json:"data_shards"`
	Parity     int      `json:"parity_shards"`
	Drives     []string `json:"drives"`
	Generation uint64   `json:"generation"`
}

func (f Format) total() int {
	return f.Data + f.Parity
}

func (f Format) validate() error {
	switch {
	case f.Version != formatVersion:
		return fmt.Errorf("unsupported format version %d", f.Version)
	case f.SetID == "" || f.DriveID == "":
		return errors.New("format has no set or drive id")
	case f.Data < 1 || f.Parity < 1:
		return fmt.Errorf("format has invalid geometry %d+%d", f.Data, f.Parity)
	case len(f.Drives) != f.total():
		return fmt.Errorf("format lists %d drives for %d shards", len(f.Drives), f.total())
	case f.Index < 0 || f.Index >= len(f.Drives):
		return fmt.Errorf("format index %d outside %d drives", f.Index, len(f.Drives))
	}
	return nil
}

// MetaDir is where a drive keeps a copy of the metadata store once metadata mirroring lands; it
// sits next to the format so both travel with the drive.
func MetaDir(root string) string {
	return filepath.Join(root, SystemDirName, metaDirName)
}

func formatPath(root string) string {
	return filepath.Join(root, SystemDirName, FormatFile)
}

func newID() (string, error) {
	var b [idBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate drive id: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

func readFormat(root string) (Format, error) {
	raw, err := os.ReadFile(formatPath(root))
	if err != nil {
		return Format{}, err
	}

	var f Format
	if err := json.Unmarshal(raw, &f); err != nil {
		return Format{}, fmt.Errorf("decode %s: %w", formatPath(root), err)
	}
	if err := f.validate(); err != nil {
		return Format{}, fmt.Errorf("%s: %w", formatPath(root), err)
	}
	return f, nil
}

func writeFormat(root string, f Format) error {
	dir := filepath.Join(root, SystemDirName)
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	raw, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fmt.Errorf("encode format: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".format-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp format in %s: %w", dir, err)
	}
	cleanup := func() { _ = os.Remove(tmp.Name()) }

	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close %s: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), formatPath(root)); err != nil {
		cleanup()
		return fmt.Errorf("install %s: %w", formatPath(root), err)
	}

	if err := syncDir(dir); err != nil {
		return err
	}
	return syncDir(root)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open dir %s for sync: %w", dir, err)
	}

	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return fmt.Errorf("sync dir %s: %w", dir, syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close dir %s: %w", dir, closeErr)
	}
	return nil
}

type driveKind int

const (
	kindFormatted driveKind = iota
	kindEmpty
	kindForeignData
	kindUnavailable
)

type inspection struct {
	path   string
	kind   driveKind
	format Format
	err    error
}

func inspect(path string) inspection {
	f, err := readFormat(path)
	if err == nil {
		return inspection{path: path, kind: kindFormatted, format: f}
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return inspection{path: path, kind: kindUnavailable, err: err}
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return inspection{path: path, kind: kindUnavailable, err: err}
	}
	for _, e := range entries {
		if !ignoredEntries[e.Name()] {
			return inspection{path: path, kind: kindForeignData, err: fmt.Errorf("%s holds %q but no %s", path, e.Name(), filepath.Join(SystemDirName, FormatFile))}
		}
	}
	return inspection{path: path, kind: kindEmpty}
}
