package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage/driveset"
)

var openedDriveSet atomic.Pointer[driveset.Set]

// DriveSet is the drive set opened with the database, or nil without one.
func DriveSet() *driveset.Set {
	return openedDriveSet.Load()
}

func SetDriveSetForTest(set *driveset.Set) {
	openedDriveSet.Store(set)
}

func usesDriveSet(cfg *serverConfig) bool {
	return len(cfg.Storage.Drives) >= minDriveSetSize && !cfg.Cluster.Enabled
}

// metadataExists reports whether a database was created before: in the data directory, or as
// metadata copies on the drives.
func metadataExists(cfg *serverConfig) bool {
	if storeExists(cfg.DataDirectory) {
		return true
	}
	if len(cfg.Storage.Drives) < minDriveSetSize {
		return false
	}
	for _, drive := range cfg.Storage.Drives {
		if dirExists(filepath.Join(drive, driveset.SystemDirName, "meta")) {
			return true
		}
	}
	return false
}

type mirrorDrives struct {
	set *driveset.Set
}

func (m mirrorDrives) SetID() string              { return m.set.ID }
func (m mirrorDrives) DriveCount() int            { return m.set.Total() }
func (m mirrorDrives) DriveRoot(index int) string { return m.set.Drive(index).Path() }
func (m mirrorDrives) DriveID(index int) string   { return m.set.Drive(index).ID() }

// DriveWritable also checks the drive format, so a wiped drive leaves the mirror before the drive
// set notices it.
func (m mirrorDrives) DriveWritable(index int) bool {
	d := m.set.Drive(index)
	return d.Writable() && d.RootPresent()
}

func (m mirrorDrives) ReportDriveError(index int, err error) {
	m.set.Drive(index).ReportError(err)
}

func openDriveSet(cfg *serverConfig) (*driveset.Set, error) {
	set, err := driveset.Open(cfg.Storage.Drives, cfg.Storage.Parity)
	if err != nil {
		return nil, fmt.Errorf("open drive set: %w", err)
	}
	return set, nil
}

func openDatabase(cfg *serverConfig, set *driveset.Set) error {
	if set == nil {
		return database.Init(cfg.DataDirectory, cfg.Storage.SyncWrites)
	}

	if err := os.MkdirAll(cfg.DataDirectory, 0o755); err != nil {
		return fmt.Errorf("create data directory %s: %w", cfg.DataDirectory, err)
	}

	err := database.InitMirror(context.Background(), database.MirrorOptions{
		Drives:      mirrorDrives{set: set},
		Copies:      cfg.Storage.MetadataCopies,
		SyncWrites:  cfg.Storage.SyncWrites,
		LegacyStore: filepath.Join(cfg.DataDirectory, storeDirName),
	})
	if err != nil {
		return err
	}

	set.OnReplace(func(int) { database.LocalStore().Kick() })
	return nil
}
