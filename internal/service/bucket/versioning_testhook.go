package bucket

func SuspendVersioningIgnoringObjectLockForTest(name string) error {
	_, err := updateBucketInfo(name, func(info *BucketInfo) {
		setVersioningFields(info, false)
	})
	return err
}
