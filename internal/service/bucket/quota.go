package bucket

import (
	"errors"
	"fmt"

	"github.com/anclavehq/hangar/internal/storage"
)

var ErrQuotaExceeded = errors.New("quota exceeded")

func GetUsage(name string) (int64, int64, error) {
	usage, err := storage.ReadBucketUsage(name)
	if err != nil {
		return 0, 0, fmt.Errorf("read usage of bucket %s: %w", name, err)
	}
	return usage.Bytes, usage.Objects, nil
}

func UpdateQuota(name string, maxBytes, maxObjects int64) (*BucketInfo, error) {
	if maxBytes < 0 || maxObjects < 0 {
		return nil, fmt.Errorf("%w: quota values must be >= 0", ErrInvalidArgument)
	}

	return updateBucketInfo(name, func(info *BucketInfo) {
		info.MaxBytes = maxBytes
		info.MaxObjects = maxObjects
	})
}
