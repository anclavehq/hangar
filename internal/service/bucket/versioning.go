package bucket

import (
	"errors"
	"fmt"
)

var ErrVersioningLocked = errors.New("versioning cannot be suspended on a bucket with object lock enabled")

type VersioningState int

const (
	VersioningUnversioned VersioningState = iota
	VersioningActive
	VersioningSuspended
)

func (b *BucketInfo) Versioning() VersioningState {
	switch {
	case b == nil:
		return VersioningUnversioned
	case b.VersioningEnabled:
		return VersioningActive
	case b.VersioningConfigured:
		return VersioningSuspended
	}
	return VersioningUnversioned
}

func UpdateVersioning(name string, enabled bool) (*BucketInfo, error) {
	return updateBucketInfoChecked(name, func(info *BucketInfo) error {
		if !enabled && info.ObjectLockEnabled {
			return fmt.Errorf("%w: %s", ErrVersioningLocked, name)
		}
		if !enabled && info.HasReplication {
			return fmt.Errorf("%w: %s", ErrVersioningReplicated, name)
		}

		setVersioningFields(info, enabled)
		return nil
	})
}

func setVersioningFields(info *BucketInfo, enabled bool) {
	info.VersioningEnabled = enabled
	info.VersioningConfigured = true
}
