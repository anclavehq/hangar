package storage

import (
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

var ErrMetadataNotFound = errors.New("metadata not found")

type Metadatas struct {
	Bucket string `json:"-"`

	Key            string   `json:"key"`
	ETag           string   `json:"etag"`
	Size           int64    `json:"size"`
	ContentType    string   `json:"content_type"`
	CreatedAt      int64    `json:"created_at"`
	ObjectHash     string   `json:"object_hash"`
	ChunkHashes    []string `json:"chunk_hashes"`
	VersionID      string   `json:"version_id,omitempty"`
	IsDeleteMarker bool     `json:"is_delete_marker,omitempty"`
	PartSizes      []int64  `json:"part_sizes,omitempty"`
	ChunkSize      int64    `json:"chunk_size,omitempty"`
	InlineID       string   `json:"inline_id,omitempty"`

	SSEAlgorithm         string   `json:"sse_algorithm,omitempty"`
	SSECustomerKeyMD5    string   `json:"sse_customer_key_md5,omitempty"`
	SSESalt              []byte   `json:"sse_salt,omitempty"`
	SSENoncePrefix       []byte   `json:"sse_nonce_prefix,omitempty"`
	SSEPartNumbers       []int    `json:"sse_part_numbers,omitempty"`
	SSEPartChunkCounts   []int    `json:"sse_part_chunk_counts,omitempty"`
	SSEPartNoncePrefixes [][]byte `json:"sse_part_nonce_prefixes,omitempty"`
	SSEPartKeySalts      [][]byte `json:"sse_part_key_salts,omitempty"`
	SSEKeyID             string   `json:"sse_key_id,omitempty"`
	SSEContext           string   `json:"sse_context,omitempty"`
	SSEBucketKeyEnabled  bool     `json:"sse_bucket_key_enabled,omitempty"`
	SSESealedKey         []byte   `json:"sse_sealed_key,omitempty"`
	SSEKeyVersion        int64    `json:"sse_key_version,omitempty"`
	SSEKeyCheck          []byte   `json:"sse_key_check,omitempty"`

	ChecksumAlgorithm string `json:"checksum_algorithm,omitempty"`
	ChecksumValue     string `json:"checksum_value,omitempty"`

	ObjectLockMode             string `json:"object_lock_mode,omitempty"`
	ObjectLockRetainUntilMilli int64  `json:"object_lock_retain_until_milli,omitempty"`
	ObjectLockLegalHold        bool   `json:"object_lock_legal_hold,omitempty"`

	Tags []Tag `json:"tags,omitempty"`

	ReplicationStatus string             `json:"replication_status,omitempty"`
	ReplicationStates []ReplicationState `json:"replication_states,omitempty"`

	ObjectHeaders
}

type ReplicationState struct {
	Target   string `json:"target"`
	Status   string `json:"status"`
	Attempts int64  `json:"attempts,omitempty"`
	RetryAt  int64  `json:"retry_at,omitempty"`
}

type ObjectHeaders struct {
	CacheControl       string            `json:"cache_control,omitempty"`
	ContentDisposition string            `json:"content_disposition,omitempty"`
	ContentEncoding    string            `json:"content_encoding,omitempty"`
	ContentLanguage    string            `json:"content_language,omitempty"`
	Expires            string            `json:"expires,omitempty"`
	UserMetadata       map[string]string `json:"user_metadata,omitempty"`

	WebsiteRedirectLocation string `json:"website_redirect_location,omitempty"`
}

type Tag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func StoreMetadataInBucket(bucket string, metadata *Metadatas) error {
	if err := ActiveMetadataStore().PutRaw(bucket, metadata.Key, encodeMetadata(metadata)); err != nil {
		return fmt.Errorf("failed to store metadata: %w", err)
	}
	return nil
}

func DeleteMetadataFromBucket(bucket, filename string) (*Metadatas, error) {
	data, err := ActiveMetadataStore().DeleteRaw(bucket, filename)
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, pebble.ErrNotFound
		}
		return nil, fmt.Errorf("failed to delete metadata: %w", err)
	}
	return decodeBucketMetadata(bucket, data)
}

func ScanBucketMetadata(bucket, after string, limit int) ([]*Metadatas, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}

	prefix := LocalMetadataStore{}.key(bucket, "")
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, fmt.Errorf("iterate metadata of %s: %w", bucket, err)
	}
	defer iter.Close()

	start := prefix
	if after != "" {
		start = append(LocalMetadataStore{}.key(bucket, after), 0)
	}

	var out []*Metadatas
	for iter.SeekGE(start); iter.Valid() && len(out) < limit; iter.Next() {
		m, err := decodeBucketMetadata(bucket, iter.Value())
		if err != nil {
			return nil, fmt.Errorf("decode metadata %s: %w", iter.Key(), err)
		}
		out = append(out, m)
	}
	return out, nil
}

func GetMetadataFromBucket(bucket, filename string) (*Metadatas, error) {
	data, err := ActiveMetadataStore().GetRaw(bucket, filename)
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrMetadataNotFound
		}
		return nil, fmt.Errorf("failed to get metadata: %w", err)
	}
	return decodeBucketMetadata(bucket, data)
}
