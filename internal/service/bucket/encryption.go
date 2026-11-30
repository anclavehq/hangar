package bucket

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/sse"
)

const (
	EncryptionAES256 = "AES256"
	EncryptionKMS    = "aws:kms"
)

var (
	ErrEncryptionNotFound         = errors.New("encryption configuration not found")
	ErrEncryptionAlgorithmInvalid = errors.New("unsupported SSEAlgorithm: only AES256 and aws:kms are supported")
)

type EncryptionConfig struct {
	Algorithm        string `json:"algorithm"`
	KMSKeyID         string `json:"kms_key_id,omitempty"`
	BucketKeyEnabled bool   `json:"bucket_key_enabled,omitempty"`
}

func encryptionKey(bucket string) []byte {
	return []byte(fmt.Sprintf("encryption:%s", bucket))
}

func normalizeEncryption(cfg *EncryptionConfig) (*EncryptionConfig, error) {
	switch cfg.Algorithm {
	case EncryptionAES256:
		return cfg, nil

	case EncryptionKMS:
		if cfg.KMSKeyID == "" {
			return cfg, nil
		}
		id, err := sse.ParseKMSKeyReference(cfg.KMSKeyID)
		if err != nil {
			return nil, err
		}
		normalized := *cfg
		normalized.KMSKeyID = id
		return &normalized, nil
	}

	return nil, fmt.Errorf("%w: %q", ErrEncryptionAlgorithmInvalid, cfg.Algorithm)
}

func PutEncryption(bucket string, cfg *EncryptionConfig) error {
	cfg, err := normalizeEncryption(cfg)
	if err != nil {
		return err
	}

	unlock := lockBucket(bucket)
	defer unlock()

	if _, err := GetBucket(bucket); err != nil {
		return err
	}

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal encryption: %w", err)
	}

	return db.Put(encryptionKey(bucket), data)
}

var cachedEncryption = database.NewRecordCache[EncryptionConfig]()

func GetEncryption(bucket string) (*EncryptionConfig, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	cfg, err := cachedEncryption.Get(db, encryptionKey(bucket), decodeEncryptionConfig)
	switch {
	case err == nil:
		return &cfg, nil
	case errors.Is(err, pebble.ErrNotFound):
		return nil, ErrEncryptionNotFound
	default:
		return nil, fmt.Errorf("get encryption: %w", err)
	}
}

func decodeEncryptionConfig(data []byte) (EncryptionConfig, error) {
	var cfg EncryptionConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return EncryptionConfig{}, fmt.Errorf("unmarshal encryption: %w", err)
	}
	return cfg, nil
}

func DeleteEncryption(bucket string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	return db.Delete(encryptionKey(bucket))
}
