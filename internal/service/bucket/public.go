package bucket

func UpdatePublic(name string, public bool) (*BucketInfo, error) {
	return updateBucketInfo(name, func(info *BucketInfo) {
		info.Public = public
	})
}
