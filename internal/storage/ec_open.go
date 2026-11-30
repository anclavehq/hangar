package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/phuslu/log"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/diskspace"
	"github.com/sowahq/hangar/internal/storage/driveset"
)

func legacyChunksRoot() string {
	return filepath.Join(config.DataPath(), chunksDirName)
}

// OpenChunkBackend installs the chunk storage the configuration describes and returns the drive
// set store, or nil when chunks live in a single directory.
func OpenChunkBackend() (*LocalECChunkStore, error) {
	drives := config.StorageDrives()
	if len(drives) == 0 {
		SetChunkBackend(nil)
		diskspace.ConfigureMetadataCopies(0)
		if drive := config.SingleStorageDrive(); drive != "" {
			diskspace.ConfigureDrives([]string{drive}, 1, 0)
		} else {
			diskspace.ConfigureDrives(nil, 0, 0)
		}
		return nil, openSingleDirectory()
	}

	set, err := openedOrNewDriveSet(drives)
	if err != nil {
		return nil, err
	}

	store, err := NewLocalECChunkStore(set, legacyChunksRoot())
	if err != nil {
		return nil, err
	}

	SetChunkStore(store)
	SetChunkBackend(store)
	byIndex := make([]string, 0, len(set.Drives()))
	for _, d := range set.Drives() {
		byIndex = append(byIndex, d.Path())
	}
	diskspace.ConfigureDrives(byIndex, set.Data, set.Parity)
	diskspace.ConfigureMetadataCopies(config.MetadataCopies())

	if store.legacy.Load() {
		log.Warn().Str("path", legacyChunksRoot()).Msg("Chunks from the single-directory layout found: they stay readable and are moved onto the drive set in the background")
	}
	if _, err := countDegraded(); err != nil {
		return nil, err
	}

	log.Info().Str("set", set.ID).Int("drives", set.Total()).Int("data", set.Data).Int("parity", set.Parity).Int("writable", set.WritableCount()).Msg("Drive set ready")
	return store, nil
}

// openedOrNewDriveSet reuses the drive set opened with the metadata copies, so both see the same
// drive states.
func openedOrNewDriveSet(drives []string) (*driveset.Set, error) {
	if set := config.DriveSet(); set != nil && sameDrives(set, drives) {
		return set, nil
	}

	set, err := driveset.Open(drives, config.StorageParity())
	if err != nil {
		return nil, fmt.Errorf("open drive set: %w", err)
	}
	return set, nil
}

func sameDrives(set *driveset.Set, drives []string) bool {
	if set.Total() != len(drives) {
		return false
	}
	for _, d := range set.Drives() {
		if !slices.Contains(drives, d.Path()) {
			return false
		}
	}
	return true
}

func openSingleDirectory() error {
	root := config.ChunksPath()
	if legacy := legacyChunksRoot(); root != legacy && hasChunkFiles(legacy) {
		return fmt.Errorf("storage.drives moves chunks to %s but %s still holds chunks: move that directory to the drive or remove storage.drives", root, legacy)
	}

	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create chunks directory %s: %w", root, err)
	}
	return nil
}
