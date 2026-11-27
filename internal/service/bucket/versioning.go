package bucket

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
	return updateBucketInfo(name, func(info *BucketInfo) {
		info.VersioningEnabled = enabled
		info.VersioningConfigured = true
	})
}
