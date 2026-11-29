package bucket

func UpdatePublic(name string, public bool) (*BucketInfo, error) {
	return updateBucketInfoChecked(name, func(info *BucketInfo) error {
		if public && info.PublicAccessBlock != nil && info.PublicAccessBlock.BlockPublicAcls {
			return ErrPublicBucketBlocked
		}

		info.Public = public
		return nil
	})
}
