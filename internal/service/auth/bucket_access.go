package auth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sowahq/hangar/internal/database"
)

func RevokeBucketAccess(bucket string, commit func([]database.BatchOp) error) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	tokenWriteMu.Lock()
	defer tokenWriteMu.Unlock()

	s3KeyWriteMu.Lock()
	defer s3KeyWriteMu.Unlock()

	tokenOps, err := bucketTokenDeletions(db, bucket)
	if err != nil {
		return fmt.Errorf("collect tokens of bucket %s: %w", bucket, err)
	}

	keyOps, err := s3KeyBucketRemovals(db, bucket)
	if err != nil {
		return fmt.Errorf("collect s3 keys scoped to bucket %s: %w", bucket, err)
	}

	return commit(append(tokenOps, keyOps...))
}

func bucketTokenDeletions(db *database.PebbleDB, bucket string) ([]database.BatchOp, error) {
	prefix := []byte("token:")

	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, err
	}
	defer iter.Close()

	var ops []database.BatchOp
	for iter.First(); iter.Valid(); iter.Next() {
		var tok Token
		if err := json.Unmarshal(iter.Value(), &tok); err != nil {
			continue
		}
		if tok.BucketName != bucket {
			continue
		}

		ops = append(ops, database.BatchOp{Key: bytes.Clone(iter.Key()), Delete: true})
	}
	return ops, iter.Error()
}

func s3KeyBucketRemovals(db *database.PebbleDB, bucket string) ([]database.BatchOp, error) {
	iter, err := db.NewIteratorWithPrefix([]byte(s3KeyPrefix))
	if err != nil {
		return nil, err
	}
	defer iter.Close()

	var ops []database.BatchOp
	for iter.First(); iter.Valid(); iter.Next() {
		var stored S3Key
		if err := json.Unmarshal(iter.Value(), &stored); err != nil {
			continue
		}
		if !slices.Contains(stored.Buckets, bucket) {
			continue
		}

		stored.Buckets = slices.DeleteFunc(slices.Clone(stored.Buckets), func(b string) bool { return b == bucket })
		if len(stored.Buckets) == 0 {
			stored.BucketsRevoked = true
		}

		data, err := json.Marshal(&stored)
		if err != nil {
			return nil, fmt.Errorf("marshal s3 key %s: %w", stored.AccessKeyID, err)
		}
		ops = append(ops, database.BatchOp{Key: bytes.Clone(iter.Key()), Value: data})
	}
	return ops, iter.Error()
}
