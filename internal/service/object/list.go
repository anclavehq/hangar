package object

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/pkg/pathutil"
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
	page := &listPage{
		req:          req,
		searchPrefix: searchPrefix,
		startKey:     startKey,
		skipStartKey: skipStartKey,
		seenPrefixes: map[string]struct{}{},
		result:       &ListObjectsV2Result{},
	}

	store := storage.ActiveMetadataStore()
	seek := searchPrefix + max(req.Prefix, startKey)
	for seek != "" {
		page.resumeAt = ""
		if err := store.ListRaw(searchPrefix+req.Prefix, seek, page.visit); err != nil {
			return nil, fmt.Errorf("list objects of %s: %w", req.Bucket, err)
		}
		seek = page.resumeAt
	}

	page.result.KeyCount = len(page.result.Objects) + len(page.result.CommonPrefixes)
	return page.result, nil
}

type listPage struct {
	req          *ListObjectsV2Request
	searchPrefix string
	startKey     string
	skipStartKey bool
	seenPrefixes map[string]struct{}
	result       *ListObjectsV2Result

	resumeAt string
}

func (p *listPage) full() bool {
	return len(p.result.Objects)+len(p.result.CommonPrefixes) >= p.req.MaxKeys
}

func (p *listPage) truncate(objectKey string) bool {
	p.result.IsTruncated = true
	p.result.NextContinuationToken = EncodeContinuationToken(objectKey)
	return false
}

// visit takes the next listed record. After a common prefix it stops the listing and sets
// resumeAt past every key under that prefix, so the listing restarts there.
func (p *listPage) visit(key, value []byte) bool {
	objectKey := strings.TrimPrefix(string(key), p.searchPrefix)
	if p.skipStartKey && objectKey == p.startKey {
		return true
	}

	meta, err := storage.DecodeListEntry(value)
	if err != nil || meta.IsDeleteMarker {
		return true
	}

	if p.req.Delimiter != "" {
		rest := objectKey[len(p.req.Prefix):]
		if idx := strings.Index(rest, p.req.Delimiter); idx >= 0 {
			return p.visitCommonPrefix(objectKey, p.req.Prefix+rest[:idx+len(p.req.Delimiter)])
		}
	}

	if p.full() {
		return p.truncate(objectKey)
	}
	p.result.Objects = append(p.result.Objects, ObjectInfo{
		Key:         objectKey,
		Filename:    pathutil.ExtractFilename(objectKey),
		ETag:        meta.ETag,
		Size:        meta.Size,
		ContentType: meta.ContentType,
		CreatedAt:   meta.CreatedAt,
		ObjectHash:  meta.ObjectHash,
	})
	return true
}

func (p *listPage) visitCommonPrefix(objectKey, commonPrefix string) bool {
	if _, ok := p.seenPrefixes[commonPrefix]; ok {
		return true
	}
	if p.skipStartKey && commonPrefix <= p.startKey {
		return true
	}
	if p.full() {
		return p.truncate(objectKey)
	}

	p.seenPrefixes[commonPrefix] = struct{}{}
	p.result.CommonPrefixes = append(p.result.CommonPrefixes, commonPrefix)

	if upper := prefixUpperBound([]byte(p.searchPrefix + commonPrefix)); upper != nil {
		p.resumeAt = string(upper)
		return false
	}
	return true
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
