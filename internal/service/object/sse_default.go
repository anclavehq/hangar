package object

import "github.com/sowahq/hangar/internal/service/bucket"

func withBucketDefaultSSE(bucketName string, requested *SSERequest) *SSERequest {
	if requested != nil {
		return withBucketDefaultKMSKey(bucketName, requested)
	}

	cfg, err := bucket.GetEncryption(bucketName)
	if err != nil {
		return nil
	}

	switch cfg.Algorithm {
	case bucket.EncryptionAES256:
		return &SSERequest{Algorithm: SSEAlgoS3}
	case bucket.EncryptionKMS:
		return &SSERequest{Algorithm: SSEAlgoKMS, KMSKeyID: cfg.KMSKeyID, BucketKeyEnabled: cfg.BucketKeyEnabled}
	}
	return nil
}

func withBucketDefaultKMSKey(bucketName string, requested *SSERequest) *SSERequest {
	if requested.Algorithm != SSEAlgoKMS || requested.KMSKeyID != "" {
		return requested
	}

	cfg, err := bucket.GetEncryption(bucketName)
	if err != nil || cfg.Algorithm != bucket.EncryptionKMS {
		return requested
	}

	merged := *requested
	merged.KMSKeyID = cfg.KMSKeyID
	merged.BucketKeyEnabled = requested.BucketKeyEnabled || cfg.BucketKeyEnabled
	return &merged
}
