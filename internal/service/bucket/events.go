package bucket

import "sync/atomic"

var eventSettingsGeneration atomic.Uint64

func bumpEventSettings() {
	eventSettingsGeneration.Add(1)
}

func (b *BucketInfo) EventSettingsCurrent() bool {
	return b.eventSettingsGen == eventSettingsGeneration.Load()
}
