package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/phuslu/log"
)

const (
	systemDirName  = ".hangar"
	copyDirName    = "meta"
	stateFileName  = "meta-state.json"
	stateVersion   = 1
	stateFileMode  = 0o644
	copyTempPrefix = "meta.tmp-"
	copyOldPrefix  = "meta.old-"
)

func copyDir(root string) string {
	return filepath.Join(root, systemDirName, copyDirName)
}

func statePath(root string) string {
	return filepath.Join(root, systemDirName, stateFileName)
}

// mirrorState is written to every drive each time the set of up-to-date copies changes. A copy
// left out of the newest state missed writes, so it is never trusted as the source of a rebuild,
// even when the copies that hold the latest writes are unavailable.
type mirrorState struct {
	Version    int      `json:"version"`
	SetID      string   `json:"set_id"`
	Generation uint64   `json:"generation"`
	Current    []string `json:"current"`
}

func (s mirrorState) isCurrent(driveID string) bool {
	return s.Generation == 0 || slices.Contains(s.Current, driveID)
}

func readState(root string) (mirrorState, error) {
	raw, err := os.ReadFile(statePath(root))
	if err != nil {
		return mirrorState{}, err
	}

	var s mirrorState
	if err := json.Unmarshal(raw, &s); err != nil {
		return mirrorState{}, fmt.Errorf("decode %s: %w", statePath(root), err)
	}
	if s.Version != stateVersion {
		return mirrorState{}, fmt.Errorf("%s: unsupported version %d", statePath(root), s.Version)
	}
	return s, nil
}

// newestState returns the most recent state any reachable drive of the set holds.
func newestState(drives MirrorDrives) mirrorState {
	var newest mirrorState
	for i := range drives.DriveCount() {
		if !drives.DriveWritable(i) {
			continue
		}

		s, err := readState(drives.DriveRoot(i))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				log.Warn().Err(err).Int("drive", i).Msg("Unreadable metadata mirror state ignored")
			}
			continue
		}
		if s.SetID == drives.SetID() && s.Generation > newest.Generation {
			newest = s
		}
	}
	return newest
}

// publishState records the live copies on every writable drive; the caller holds commitMu. It
// fails only when no drive took the record.
func (m *mirror) publishState() error {
	m.stateGen++
	s := mirrorState{Version: stateVersion, SetID: m.drives.SetID(), Generation: m.stateGen}
	for _, c := range m.live {
		s.Current = append(s.Current, m.drives.DriveID(c.drive))
	}

	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode metadata mirror state: %w", err)
	}

	var errs []error
	written := 0
	for i := range m.drives.DriveCount() {
		if !m.drives.DriveWritable(i) {
			continue
		}
		if err := writeFileAtomic(statePath(m.drives.DriveRoot(i)), raw, stateFileMode); err != nil {
			errs = append(errs, fmt.Errorf("drive %d: %w", i, err))
			continue
		}
		written++
	}

	if written == 0 {
		m.stateDirty = true
		return fmt.Errorf("record metadata mirror state on any drive: %w", errors.Join(errs...))
	}
	m.stateDirty = false
	if len(errs) > 0 {
		log.Warn().Err(errors.Join(errs...)).Msg("Metadata mirror state not recorded on every drive")
	}
	return nil
}

func writeFileAtomic(path string, data []byte, mode fs.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	cleanup := func() { _ = os.Remove(tmp.Name()) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write %s: %w", tmp.Name(), err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("chmod %s: %w", tmp.Name(), err)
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
	if err := os.Rename(tmp.Name(), path); err != nil {
		cleanup()
		return fmt.Errorf("install %s: %w", path, err)
	}
	return syncDir(dir)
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
