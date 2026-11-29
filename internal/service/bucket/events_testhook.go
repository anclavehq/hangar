package bucket

func SetEmitEventsForTest(name string, emit bool) error {
	_, err := updateBucketInfo(name, func(info *BucketInfo) {
		info.EmitEvents = emit
	})
	bumpEventSettings()
	return err
}
