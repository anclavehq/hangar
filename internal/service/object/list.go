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
	Objects               []ObjectInfo `json:"objects"`
	Count                 int          `json:"count"`
	IsTruncated           bool         `json:"is_truncated"`
	NextContinuationToken string       `json:"next_continuation_token,omitempty"`
}

type ListObjectsRequest struct {
	Bucket            string
	Prefix            string
	MaxKeys           int
	ContinuationToken string
}

func ListObjectsInBucket(ctx context.Context, req ListObjectsRequest) (*ListObjectsResponse, error) {
	page, err := ListObjectsV2(&ListObjectsV2Request{
		Bucket:            req.Bucket,
		Prefix:            req.Prefix,
		MaxKeys:           req.MaxKeys,
		ContinuationToken: req.ContinuationToken,
	})
	if err != nil {
		return nil, err
	}

	objects := make([]ObjectInfo, 0, len(page.Objects))
	for _, info := range page.Objects {
		if info.ObjectHash == "" {
			resolved, ok := resolveListedObjectHash(ctx, req.Bucket, info.Key)
			if !ok {
				continue
			}
			info.ObjectHash = resolved
		}

		info.Filename = pathutil.ExtractFilename(info.Key)
		objects = append(objects, info)
	}

	return &ListObjectsResponse{
		Objects:               objects,
		Count:                 len(objects),
		IsTruncated:           page.IsTruncated,
		NextContinuationToken: page.NextContinuationToken,
	}, nil
}

func resolveListedObjectHash(ctx context.Context, bucket, key string) (string, bool) {
	metadata, err := storage.GetMetadataFromBucket(bucket, key)
	if err != nil {
		return "", false
	}

	hash, err := ResolveObjectHash(ctx, bucket, metadata)
	if err != nil {
		log.Warn().Err(err).Str("bucket", bucket).Str("key", key).Msg("Skipping object whose hash could not be computed")
		return "", false
	}
	return hash, true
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
