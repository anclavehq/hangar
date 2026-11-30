package storage

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

const (
	mpuPrefix     = "mpu:"
	mpuPartPrefix = "mpupart:"
	mpuSep        = "\x00"
)

var (
	ErrMultipartNotFound     = errors.New("multipart upload not found")
	ErrMultipartPartNotFound = errors.New("multipart part not found")
)

type MultipartHeader struct {
	UploadID  string `json:"upload_id"`
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	CreatedAt int64  `json:"created_at"`

	ContentType         string `json:"content_type,omitempty"`
	SSEAlgorithm        string `json:"sse_algorithm,omitempty"`
	SSECustomerKeyMD5   string `json:"sse_customer_key_md5,omitempty"`
	SSESalt             []byte `json:"sse_salt,omitempty"`
	SSENoncePrefix      []byte `json:"sse_nonce_prefix,omitempty"`
	SSEKeyID            string `json:"sse_key_id,omitempty"`
	SSEContext          string `json:"sse_context,omitempty"`
	SSEBucketKeyEnabled bool   `json:"sse_bucket_key_enabled,omitempty"`
	SSESealedKey        []byte `json:"sse_sealed_key,omitempty"`
	SSEKeyVersion       int64  `json:"sse_key_version,omitempty"`
	SSEKeyCheck         []byte `json:"sse_key_check,omitempty"`

	ChecksumAlgorithm string `json:"checksum_algorithm,omitempty"`

	ObjectLockMode             string `json:"object_lock_mode,omitempty"`
	ObjectLockRetainUntilMilli int64  `json:"object_lock_retain_until_milli,omitempty"`
	ObjectLockLegalHold        bool   `json:"object_lock_legal_hold,omitempty"`

	Tags []Tag `json:"tags,omitempty"`

	ObjectHeaders
}

type MultipartPart struct {
	PartNumber  int      `json:"part_number"`
	Size        int64    `json:"size"`
	ETag        string   `json:"etag"`
	ChunkHashes []string `json:"chunk_hashes"`
	UploadedAt  int64    `json:"uploaded_at"`
	ChunkSize   int64    `json:"chunk_size,omitempty"`

	SSENoncePrefix []byte `json:"sse_nonce_prefix,omitempty"`
	SSEKeySalt     []byte `json:"sse_key_salt,omitempty"`

	ChecksumAlgorithm string `json:"checksum_algorithm,omitempty"`
	ChecksumValue     string `json:"checksum_value,omitempty"`
}

func mpuKey(bucket, key, uploadID string) []byte {
	return []byte(fmt.Sprintf("%s%s/%s%s%s", mpuPrefix, bucket, key, mpuSep, uploadID))
}

func mpuPartKey(bucket, key, uploadID string, partNumber int) []byte {
	return []byte(fmt.Sprintf("%s%s/%s%s%s%s%05d", mpuPartPrefix, bucket, key, mpuSep, uploadID, mpuSep, partNumber))
}

func mpuPartListPrefix(bucket, key, uploadID string) []byte {
	return []byte(fmt.Sprintf("%s%s/%s%s%s%s", mpuPartPrefix, bucket, key, mpuSep, uploadID, mpuSep))
}

func mpuBucketPrefix(bucket string) []byte {
	return []byte(fmt.Sprintf("%s%s/", mpuPrefix, bucket))
}

func StoreMultipartHeader(h *MultipartHeader) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	return db.Put(mpuKey(h.Bucket, h.Key, h.UploadID), encodeMultipartHeader(h))
}

func GetMultipartHeader(bucket, key, uploadID string) (*MultipartHeader, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	data, err := db.Get(mpuKey(bucket, key, uploadID))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrMultipartNotFound
		}
		return nil, fmt.Errorf("failed to read mpu header: %w", err)
	}
	return decodeMultipartHeader(data)
}

func FindMultipartHeader(bucket, key, uploadID string) (*MultipartHeader, error) {
	h, err := GetMultipartHeader(bucket, key, uploadID)
	if !errors.Is(err, ErrMultipartNotFound) {
		return h, err
	}
	return findEscapedMultipartHeader(bucket, key, uploadID)
}

func findEscapedMultipartHeader(bucket, key, uploadID string) (*MultipartHeader, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	iter, err := db.NewIteratorWithPrefix(mpuBucketPrefix(bucket))
	if err != nil {
		return nil, fmt.Errorf("failed to iterate mpu headers: %w", err)
	}
	defer iter.Close()

	suffix := []byte(mpuSep + uploadID)
	for iter.First(); iter.Valid(); iter.Next() {
		if !bytes.HasSuffix(iter.Key(), suffix) {
			continue
		}

		rec, ok := parseEscapedRecord(multipartHeaderFamily, iter.Key())
		if !ok || rec.key != key {
			continue
		}
		return decodeMultipartHeader(iter.Value())
	}

	if err := iter.Error(); err != nil {
		return nil, fmt.Errorf("failed to iterate mpu headers: %w", err)
	}
	return nil, ErrMultipartNotFound
}

func StoreMultipartPart(bucket, key, uploadID string, p *MultipartPart) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	return db.Put(mpuPartKey(bucket, key, uploadID, p.PartNumber), encodeMultipartPart(p))
}

func GetMultipartPart(bucket, key, uploadID string, partNumber int) (*MultipartPart, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	data, err := db.Get(mpuPartKey(bucket, key, uploadID, partNumber))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrMultipartPartNotFound
		}
		return nil, fmt.Errorf("failed to read mpu part: %w", err)
	}
	return decodeMultipartPart(data)
}

func ListMultipartParts(bucket, key, uploadID string) ([]*MultipartPart, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	prefix := mpuPartListPrefix(bucket, key, uploadID)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("failed to iterate mpu parts: %w", err)
	}
	defer iter.Close()

	var parts []*MultipartPart
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		if !bytes.HasPrefix(iter.Key(), prefix) {
			break
		}
		p, err := decodeMultipartPart(iter.Value())
		if err != nil {
			continue
		}
		parts = append(parts, p)
	}
	return parts, nil
}

func DeleteMultipart(bucket, key, uploadID string) ([][]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	toDelete, err := multipartRecordKeys(db, bucket, key, uploadID)
	if err != nil {
		return nil, err
	}

	if err := db.DeleteBatch(toDelete); err != nil {
		return nil, fmt.Errorf("failed to delete mpu records: %w", err)
	}
	return toDelete, nil
}

func multipartRecordKeys(db *database.PebbleDB, bucket, key, uploadID string) ([][]byte, error) {
	keys := [][]byte{mpuKey(bucket, key, uploadID)}

	prefix := mpuPartListPrefix(bucket, key, uploadID)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("failed to iterate mpu parts: %w", err)
	}
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		if !bytes.HasPrefix(iter.Key(), prefix) {
			break
		}
		keys = append(keys, append([]byte(nil), iter.Key()...))
	}
	if err := iter.Close(); err != nil {
		return nil, fmt.Errorf("failed to close iterator: %w", err)
	}
	return keys, nil
}

func ScanBucketMultiparts(bucket string) ([]*MultipartHeader, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	prefix := mpuBucketPrefix(bucket)
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("failed to iterate mpu headers: %w", err)
	}
	defer iter.Close()

	var out []*MultipartHeader
	for iter.SeekGE(prefix); iter.Valid(); iter.Next() {
		if !bytes.HasPrefix(iter.Key(), prefix) {
			break
		}
		h, err := decodeMultipartHeader(iter.Value())
		if err != nil {
			continue
		}
		out = append(out, h)
	}
	return out, nil
}
