package object

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/storage"
)

var (
	ErrCopySourceNotFound     = errors.New("copy source not found")
	ErrCopyPreconditionFailed = errors.New("copy source precondition failed")
	ErrInvalidCopyRange       = errors.New("copy source range is not satisfiable")
)

type CopyConditions struct {
	IfMatch           string
	IfNoneMatch       string
	IfModifiedSince   int64
	IfUnmodifiedSince int64
}

const (
	DirectiveCopy    = "COPY"
	DirectiveReplace = "REPLACE"
)

type CopyObjectRequest struct {
	SrcBucket         string
	SrcKey            string
	SrcVersion        string
	DstBucket         string
	DstKey            string
	MetadataDirective string
	ContentType       string
	Headers           storage.ObjectHeaders
	TaggingDirective  string
	Tags              []storage.Tag
	SrcSSE            *SSERequest
	DstSSE            *SSERequest
	Conditions        CopyConditions
	DstConditions     WriteConditions

	WebsiteRedirectLocation string

	ObjectLockMode             string
	ObjectLockRetainUntilMilli int64
	ObjectLockLegalHold        bool

	Origin events.OriginSource
}

func CopyObject(req *CopyObjectRequest) (*PutObjectResponse, error) {
	info, err := bucket.GetBucket(req.DstBucket)
	if err != nil {
		return nil, err
	}

	src, err := loadCopySource(req)
	if err != nil {
		return nil, err
	}

	if err := checkCopyConditions(src, req.Conditions); err != nil {
		return nil, err
	}

	srcEncrypted := src.SSEAlgorithm != SSEAlgoNone
	dstSSE, err := withBucketDefaultSSE(req.DstBucket, req.DstSSE)
	if err != nil {
		return nil, err
	}
	dstWantsEncryption := dstSSE != nil && dstSSE.Algorithm != SSEAlgoNone

	var reservation *diskspace.Reservation
	if srcEncrypted || dstWantsEncryption {
		reserved, dsErr := diskspace.Reserve(src.Size)
		if dsErr != nil {
			return nil, spaceError(dsErr)
		}
		defer reserved.Release()
		reservation = reserved
	}

	if err := checkCopyQuota(info, req.DstBucket, src.Size); err != nil {
		return nil, err
	}

	dst := copyDestinationMetadata(req, src)

	if !srcEncrypted && !dstWantsEncryption {
		return fastCopy(req, info, src, dst)
	}

	return reencryptCopy(req, dstSSE, info, src, dst, reservation)
}

func copyDestinationMetadata(req *CopyObjectRequest, src *storage.Metadatas) *storage.Metadatas {
	dst := &storage.Metadatas{
		Key:               req.DstKey,
		ContentType:       src.ContentType,
		CreatedAt:         nowMillis(),
		ChecksumAlgorithm: src.ChecksumAlgorithm,
		ChecksumValue:     src.ChecksumValue,
		ObjectHeaders:     cloneObjectHeaders(src.ObjectHeaders),
		Tags:              append([]storage.Tag(nil), src.Tags...),

		ObjectLockMode:             req.ObjectLockMode,
		ObjectLockRetainUntilMilli: req.ObjectLockRetainUntilMilli,
		ObjectLockLegalHold:        req.ObjectLockLegalHold,
	}

	if req.MetadataDirective == DirectiveReplace {
		dst.ObjectHeaders = cloneObjectHeaders(req.Headers)
		if req.ContentType != "" {
			dst.ContentType = req.ContentType
		}
	}

	if req.TaggingDirective == DirectiveReplace {
		dst.Tags = append([]storage.Tag(nil), req.Tags...)
	}

	dst.WebsiteRedirectLocation = req.WebsiteRedirectLocation

	return dst
}

func cloneObjectHeaders(h storage.ObjectHeaders) storage.ObjectHeaders {
	out := h
	if h.UserMetadata != nil {
		out.UserMetadata = make(map[string]string, len(h.UserMetadata))
		for k, v := range h.UserMetadata {
			out.UserMetadata[k] = v
		}
	}
	return out
}

func fastCopy(req *CopyObjectRequest, info *bucket.BucketInfo, src, dst *storage.Metadatas) (*PutObjectResponse, error) {
	dst.ETag = src.ETag
	dst.Size = src.Size
	dst.ObjectHash = src.ObjectHash
	dst.ChunkHashes = src.ChunkHashes
	dst.PartSizes = src.PartSizes
	dst.ChunkSize = src.ChunkSize

	storage.PinChunks(dst.ChunkHashes)
	defer storage.UnpinChunks(dst.ChunkHashes)

	if err := ensureChunksPresent(dst.ChunkHashes); err != nil {
		return nil, err
	}

	inline, err := cloneInlineSource(src)
	if err != nil {
		return nil, err
	}
	if inline != nil {
		dst.InlineID = inline.ID
	}

	if err := commitObjectWrite(objectWrite{bucket: req.DstBucket, info: info, object: dst, inline: inline, conditions: req.DstConditions, event: events.ObjectCreatedCopy, origin: req.Origin}); err != nil {
		return nil, err
	}

	if dst.ObjectHash == "" {
		hashBackfill.enqueue(req.DstBucket, dst)
	}

	return copyResponse(dst, nil), nil
}

func reencryptCopy(req *CopyObjectRequest, dstSSE *SSERequest, info *bucket.BucketInfo, src, dst *storage.Metadatas, reservation *diskspace.Reservation) (*PutObjectResponse, error) {
	reader, err := newReaderFor(src, req.SrcSSE, 0)
	if err != nil {
		return nil, err
	}

	sse, err := setupSSEWrite(context.Background(), sseTarget{bucket: req.DstBucket, key: req.DstKey}, dstSSE)
	if err != nil {
		return nil, err
	}

	teeReader, etagFn := newMD5ETagReader(reader, nil)

	ingested, err := storage.IngestObject(teeReader, sse.encParams, storage.IngestGuard{Space: reservation})
	if errors.Is(err, diskspace.ErrInsufficientStorage) {
		return nil, ErrInsufficientStorage
	}
	if err != nil {
		return nil, fmt.Errorf("copy chunk: %w", err)
	}
	defer storage.UnpinChunks(ingested.ChunkIDs)

	dst.ETag = etagFn()
	dst.Size = ingested.Size
	dst.ObjectHash = ingested.ObjectHash
	dst.ChunkHashes = ingested.ChunkIDs
	dst.ChunkSize = int64(config.ChunkSize())
	dst.InlineID = ingested.InlineID()
	sse.applyTo(dst)

	if err := commitObjectWrite(objectWrite{bucket: req.DstBucket, info: info, object: dst, inline: ingested.Inline, conditions: req.DstConditions, event: events.ObjectCreatedCopy, origin: req.Origin}); err != nil {
		return nil, err
	}

	return copyResponse(dst, sse), nil
}

func copyResponse(dst *storage.Metadatas, sse *ssePutCtx) *PutObjectResponse {
	res := &PutObjectResponse{
		Key:               dst.Key,
		ETag:              dst.ETag,
		Size:              dst.Size,
		ContentType:       dst.ContentType,
		CreatedAt:         dst.CreatedAt,
		ObjectHash:        dst.ObjectHash,
		VersionID:         dst.VersionID,
		ChecksumAlgorithm: dst.ChecksumAlgorithm,
		ChecksumValue:     dst.ChecksumValue,
	}
	if sse != nil {
		res.SSEResult = sse.result()
	}
	return res
}

func cloneInlineSource(src *storage.Metadatas) (*storage.InlinePayload, error) {
	if src.InlineID == "" {
		return nil, nil
	}

	inline, err := storage.CloneInlinePayload(src.InlineID)
	if errors.Is(err, storage.ErrInlinePayloadNotFound) {
		return nil, fmt.Errorf("%w: %v", ErrCopySourceNotFound, err)
	}
	if err != nil {
		return nil, fmt.Errorf("copy inline source %s: %w", src.Key, err)
	}
	return inline, nil
}

func ensureChunksPresent(hashes []string) error {
	store := storage.ActiveChunkStore()
	for _, h := range hashes {
		ok, err := store.Exists(h)
		if err != nil {
			return fmt.Errorf("check copy source chunk %s: %w", h, err)
		}
		if !ok {
			return fmt.Errorf("%w: chunk %s is gone", ErrCopySourceNotFound, h)
		}
		if err := storage.ReuseChunk(store, h); err != nil {
			return fmt.Errorf("restore copy source chunk %s: %w", h, err)
		}
	}
	return nil
}

func checkCopyConditions(src *storage.Metadatas, cond CopyConditions) error {
	etag := stripETagQuotes(src.ETag)
	lastModified := src.CreatedAt - src.CreatedAt%1000

	if cond.IfMatch != "" {
		if !etagAnyMatch(cond.IfMatch, etag) {
			return ErrCopyPreconditionFailed
		}
	} else if cond.IfUnmodifiedSince > 0 && lastModified > cond.IfUnmodifiedSince {
		return ErrCopyPreconditionFailed
	}

	if cond.IfNoneMatch != "" {
		if etagAnyMatch(cond.IfNoneMatch, etag) {
			return ErrCopyPreconditionFailed
		}
	} else if cond.IfModifiedSince > 0 && lastModified <= cond.IfModifiedSince {
		return ErrCopyPreconditionFailed
	}

	return nil
}

func stripETagQuotes(s string) string {
	s = strings.TrimPrefix(s, "W/")
	s = strings.Trim(s, `"`)
	return s
}

func etagAnyMatch(header, etag string) bool {
	for _, p := range strings.Split(header, ",") {
		v := strings.TrimSpace(p)
		v = strings.TrimPrefix(v, "W/")
		v = strings.Trim(v, `"`)
		if v == "*" || v == etag {
			return true
		}
	}
	return false
}

func loadCopySource(req *CopyObjectRequest) (*storage.Metadatas, error) {
	var src *storage.Metadatas
	var err error

	if req.SrcVersion != "" {
		src, err = GetVersionMetadata(req.SrcBucket, req.SrcKey, req.SrcVersion)
	} else {
		src, err = storage.GetMetadataFromBucket(req.SrcBucket, req.SrcKey)
	}
	if Unavailable(err) {
		return nil, err
	}
	if err != nil {
		return nil, ErrCopySourceNotFound
	}

	if src.IsDeleteMarker {
		return nil, ErrCopySourceNotFound
	}

	return src, nil
}

func checkCopyQuota(info *bucket.BucketInfo, dstBucket string, size int64) error {
	if info == nil || (info.MaxBytes == 0 && info.MaxObjects == 0) {
		return nil
	}

	curBytes, curObjects, usageErr := bucket.GetUsage(dstBucket)
	if usageErr != nil {
		return fmt.Errorf("failed to get usage: %w", usageErr)
	}

	if info.MaxBytes > 0 && curBytes+size > info.MaxBytes {
		return ErrQuotaExceeded
	}

	if info.MaxObjects > 0 && curObjects+1 > info.MaxObjects {
		return ErrQuotaExceeded
	}

	return nil
}
