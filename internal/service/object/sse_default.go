package object

import (
	"errors"
	"fmt"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func withBucketDefaultSSE(bucketName string, requested *SSERequest) (*SSERequest, error) {
	if requested != nil {
		return withBucketDefaultKMSKey(bucketName, requested)
	}

	cfg, err := bucketDefaultEncryption(bucketName)
	if err != nil || cfg == nil {
		return nil, err
	}

	switch cfg.Algorithm {
	case bucket.EncryptionAES256:
		return &SSERequest{Algorithm: SSEAlgoS3}, nil
	case bucket.EncryptionKMS:
		return &SSERequest{Algorithm: SSEAlgoKMS, KMSKeyID: cfg.KMSKeyID, BucketKeyEnabled: cfg.BucketKeyEnabled}, nil
	}
	return nil, nil
}

func withBucketDefaultKMSKey(bucketName string, requested *SSERequest) (*SSERequest, error) {
	if requested.Algorithm != SSEAlgoKMS || requested.KMSKeyID != "" {
		return requested, nil
	}

	cfg, err := bucketDefaultEncryption(bucketName)
	if err != nil {
		return nil, err
	}
	if cfg == nil || cfg.Algorithm != bucket.EncryptionKMS {
		return requested, nil
	}

	merged := *requested
	merged.KMSKeyID = cfg.KMSKeyID
	merged.BucketKeyEnabled = requested.BucketKeyEnabled || cfg.BucketKeyEnabled
	return &merged, nil
}

func bucketDefaultEncryption(bucketName string) (*bucket.EncryptionConfig, error) {
	cfg, err := bucket.GetEncryption(bucketName)
	if errors.Is(err, bucket.ErrEncryptionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("default encryption of %s: %w", bucketName, err)
	}
	return cfg, nil
}
