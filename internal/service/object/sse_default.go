package object

import "github.com/sowahq/hangar/internal/service/bucket"

func withBucketDefaultSSE(bucketName string, requested *SSERequest) *SSERequest {
	if requested != nil {
		return requested
	}

	cfg, err := bucket.GetEncryption(bucketName)
	if err != nil || cfg.Algorithm != "AES256" {
		return nil
	}

	return &SSERequest{Algorithm: SSEAlgoS3}
}
