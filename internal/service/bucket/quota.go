package bucket

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/storage"
)

var ErrQuotaExceeded = errors.New("quota exceeded")

func GetUsage(name string) (int64, int64, error) {
	db := database.LocalStore()
	if db == nil {
		return 0, 0, fmt.Errorf("database not initialized")
	}
	prefix := []byte(fmt.Sprintf("metadata:%s/", name))
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return 0, 0, err
	}
	defer iter.Close()

	var bytesUsed int64
	var objects int64
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		k := iter.Key()
		if !bytes.HasPrefix(k, prefix) {
			break
		}
		entry, err := storage.DecodeListEntry(iter.Value())
		if err != nil {
			continue
		}
		bytesUsed += entry.Size
		objects++
	}
	return bytesUsed, objects, nil
}

func UpdateQuota(name string, maxBytes, maxObjects int64) (*BucketInfo, error) {
	if maxBytes < 0 || maxObjects < 0 {
		return nil, fmt.Errorf("quota values must be >= 0")
	}

	return updateBucketInfo(name, func(info *BucketInfo) {
		info.MaxBytes = maxBytes
		info.MaxObjects = maxObjects
	})
}
