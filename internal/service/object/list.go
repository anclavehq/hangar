package object

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/phuslu/log"

	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/storage"
	dbutils "github.com/sowahq/hangar/pkg/database"
	"github.com/sowahq/hangar/pkg/pathutil"
)

type ObjectInfo struct {
	Key         string `json:"key"`
	Filename    string `json:"filename"`
	ETag        string `json:"etag"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
	CreatedAt   int64  `json:"created_at"`
	ObjectHash  string `json:"object_hash"`
}

type ListObjectsResponse struct {
	Objects []ObjectInfo `json:"objects"`
	Count   int          `json:"count"`
}

// ListObjectsInBucket returns a list of objects in a specific bucket
func ListObjectsInBucket(bucket, prefix string) (*ListObjectsResponse, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	var searchPrefix string
	if bucket != "" {
		searchPrefix = fmt.Sprintf("metadata:%s/", bucket)
	} else {
		searchPrefix = "metadata:"
	}

	iter, err := db.NewIteratorWithPrefix([]byte(searchPrefix))
	if err != nil {
		return nil, fmt.Errorf("failed to create iterator: %w", err)
	}
	defer iter.Close()

	var objects []ObjectInfo

	for iter.First(); iter.Valid(); iter.Next() {
		key := string(iter.Key())
		objectKey := dbutils.ExtractFilenameFromKey(key)

		// Remove bucket prefix from object key for display
		if bucket != "" {
			if strings.HasPrefix(objectKey, bucket+"/") {
				objectKey = objectKey[len(bucket)+1:]
			}
		}

		if prefix != "" && !strings.HasPrefix(objectKey, prefix) {
			continue
		}

		metadata, err := storage.GetMetadataFromBucket(bucket, objectKey)
		if err != nil {
			continue // Skip corrupted metadata
		}
		if metadata.IsDeleteMarker {
			continue
		}

		if _, err := ResolveObjectHash(context.Background(), bucket, metadata); err != nil {
			log.Warn().Err(err).Str("bucket", bucket).Str("key", objectKey).Msg("Skipping object whose hash could not be computed")
			continue
		}

		objects = append(objects, ObjectInfo{
			Key:         objectKey,
			Filename:    pathutil.ExtractFilename(objectKey),
			ETag:        metadata.ETag,
			Size:        metadata.Size,
			ContentType: metadata.ContentType,
			CreatedAt:   metadata.CreatedAt,
			ObjectHash:  metadata.ObjectHash,
		})
	}

	return &ListObjectsResponse{
		Objects: objects,
		Count:   len(objects),
	}, nil
}

type ListObjectsV2Request struct {
	Bucket            string
	Prefix            string
	Delimiter         string
	ContinuationToken string
	StartAfter        string
	MaxKeys           int
}

type ListObjectsV2Result struct {
	Objects               []ObjectInfo
	CommonPrefixes        []string
	IsTruncated           bool
	NextContinuationToken string
	KeyCount              int
}

var ErrInvalidContinuationToken = errors.New("invalid continuation token")

func EncodeContinuationToken(key string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key))
}

func DecodeContinuationToken(token string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) == 0 || !utf8.Valid(raw) {
		return "", fmt.Errorf("%w: %q", ErrInvalidContinuationToken, token)
	}
	return string(raw), nil
}

func ListObjectsV2(req *ListObjectsV2Request) (*ListObjectsV2Result, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	if req.MaxKeys <= 0 {
		req.MaxKeys = 1000
	}
	if req.MaxKeys > 1000 {
		req.MaxKeys = 1000
	}

	startKey := req.StartAfter
	skipStartKey := req.StartAfter != ""
	if req.ContinuationToken != "" {
		decoded, err := DecodeContinuationToken(req.ContinuationToken)
		if err != nil {
			return nil, err
		}
		startKey = decoded
		skipStartKey = false
	}

	searchPrefix := fmt.Sprintf("metadata:%s/", req.Bucket)
	iter, err := db.NewIteratorWithPrefix([]byte(searchPrefix))
	if err != nil {
		return nil, fmt.Errorf("failed to create iterator: %w", err)
	}
	defer iter.Close()

	seekKey := req.Prefix
	if startKey > seekKey {
		seekKey = startKey
	}

	result := &ListObjectsV2Result{}
	seenPrefixes := map[string]struct{}{}
	localMetadata := storage.MetadataStoreIsLocal()

	for valid := iter.SeekGE([]byte(searchPrefix + seekKey)); valid; valid = iter.Next() {
		objectKey := strings.TrimPrefix(string(iter.Key()), searchPrefix)

		if !strings.HasPrefix(objectKey, req.Prefix) {
			break
		}

		if skipStartKey && objectKey == startKey {
			continue
		}

		if req.Delimiter != "" {
			rest := objectKey[len(req.Prefix):]
			if idx := strings.Index(rest, req.Delimiter); idx >= 0 {
				cp := req.Prefix + rest[:idx+len(req.Delimiter)]
				if _, ok := seenPrefixes[cp]; ok {
					continue
				}
				if skipStartKey && cp <= startKey {
					continue
				}
				if meta, err := listedEntry(req.Bucket, objectKey, iter.Value(), localMetadata); err != nil || meta.IsDeleteMarker {
					continue
				}
				if len(result.Objects)+len(result.CommonPrefixes) >= req.MaxKeys {
					result.IsTruncated = true
					result.NextContinuationToken = EncodeContinuationToken(objectKey)
					break
				}
				seenPrefixes[cp] = struct{}{}
				result.CommonPrefixes = append(result.CommonPrefixes, cp)

				if upper := prefixUpperBound([]byte(searchPrefix + cp)); upper != nil {
					iter.SeekLT(upper)
				}
				continue
			}
		}

		meta, err := listedEntry(req.Bucket, objectKey, iter.Value(), localMetadata)
		if err != nil {
			continue
		}
		if meta.IsDeleteMarker {
			continue
		}

		if len(result.Objects)+len(result.CommonPrefixes) >= req.MaxKeys {
			result.IsTruncated = true
			result.NextContinuationToken = EncodeContinuationToken(objectKey)
			break
		}

		result.Objects = append(result.Objects, ObjectInfo{
			Key:         objectKey,
			Filename:    pathutil.ExtractFilename(objectKey),
			ETag:        meta.ETag,
			Size:        meta.Size,
			ContentType: meta.ContentType,
			CreatedAt:   meta.CreatedAt,
			ObjectHash:  meta.ObjectHash,
		})
	}

	result.KeyCount = len(result.Objects) + len(result.CommonPrefixes)
	return result, nil
}

func listedEntry(bucketName, key string, raw []byte, local bool) (storage.ListEntry, error) {
	if local {
		return storage.DecodeListEntry(raw)
	}

	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if err != nil {
		return storage.ListEntry{}, err
	}
	return m.ListEntry(), nil
}

func prefixUpperBound(prefix []byte) []byte {
	upper := append([]byte(nil), prefix...)
	for i := len(upper) - 1; i >= 0; i-- {
		upper[i]++
		if upper[i] != 0 {
			return upper[:i+1]
		}
	}
	return nil
}
