package object

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/pkg/pathutil"
)

var (
	ErrQuotaExceeded       = errors.New("quota exceeded")
	ErrLengthRequired      = errors.New("content-length required when quota enabled")
	ErrInsufficientStorage = errors.New("insufficient storage")
	ErrServerBusy          = storage.ErrIngestBusy
	ErrDrivesUnavailable   = storage.ErrDrivesUnavailable
)

// Unavailable reports an error from too few drives or nodes to read or store an object, which
// clients should retry rather than take as an answer.
func Unavailable(err error) bool {
	return errors.Is(err, ErrDrivesUnavailable) || errors.Is(err, database.ErrNoMetadataCopy)
}

type PutObjectRequest struct {
	Ctx           context.Context
	Bucket        string
	Key           string
	Body          io.Reader
	ContentLength int64
	ContentType   string
	SSE           *SSERequest
	BodyMD5       func() []byte

	ChecksumAlgorithm string
	ChecksumValue     string

	ObjectLockMode             string
	ObjectLockRetainUntilMilli int64
	ObjectLockLegalHold        bool

	Tags []storage.Tag

	Headers    storage.ObjectHeaders
	Conditions WriteConditions

	DeferObjectHash bool

	Event   events.Name
	Origin  events.OriginSource
	Replica *ReplicaSource
}

type PutObjectResponse struct {
	Key         string `json:"key"`
	Filename    string `json:"filename"`
	ETag        string `json:"etag"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
	CreatedAt   int64  `json:"created_at"`
	ObjectHash  string `json:"object_hash"`
	VersionID   string `json:"version_id,omitempty"`
	SSEResult

	ChecksumAlgorithm string `json:"checksum_algorithm,omitempty"`
	ChecksumValue     string `json:"checksum_value,omitempty"`
}

var versionSeq uint64

func putEvent(requested events.Name) events.Name {
	if requested == "" {
		return events.ObjectCreatedPut
	}
	return requested
}

func newVersionID() string {
	ns := time.Now().UnixNano()
	seq := atomic.AddUint64(&versionSeq, 1)
	return strconv.FormatInt(ns, 10) + "-" + strconv.FormatUint(seq, 10)
}

func nowMillis() int64 {
	return time.Now().UnixMilli()
}

func lookupBucket(name string) (*bucket.BucketInfo, error) {
	info, err := bucket.GetBucket(name)
	if err == nil {
		return info, nil
	}
	if errors.Is(err, bucket.ErrBucketNotFound) {
		return nil, nil
	}

	exists, existErr := BucketExists(name)
	if existErr != nil {
		return nil, fmt.Errorf("load bucket %s: %w", name, errors.Join(err, existErr))
	}
	if !exists {
		return nil, nil
	}
	return nil, fmt.Errorf("load bucket %s: %w", name, err)
}

func BucketExists(name string) (bool, error) {
	db := database.LocalStore()
	if db == nil {
		return false, storage.ErrDatabaseClosed
	}
	return db.Exist([]byte("bucket:" + name))
}

func PutObject(req *PutObjectRequest) (*PutObjectResponse, error) {
	reservation, err := diskspace.Reserve(req.ContentLength)
	if err != nil {
		return nil, spaceError(err)
	}
	defer reservation.Release()

	info, err := lookupBucket(req.Bucket)
	if err != nil {
		return nil, err
	}

	quotaEnabled := info != nil && (info.MaxBytes > 0 || info.MaxObjects > 0)
	if quotaEnabled {
		if req.ContentLength <= 0 {
			return nil, ErrLengthRequired
		}
		curBytes, curObjects, usageErr := bucket.GetUsage(req.Bucket)
		if usageErr != nil {
			return nil, fmt.Errorf("failed to get usage: %w", usageErr)
		}
		if info.MaxBytes > 0 && curBytes+req.ContentLength > info.MaxBytes {
			return nil, ErrQuotaExceeded
		}
		if info.MaxObjects > 0 && curObjects+1 > info.MaxObjects {
			return nil, ErrQuotaExceeded
		}
	}

	var contentType string
	var fullReader io.Reader
	if req.ContentType != "" {
		contentType = req.ContentType
		fullReader = req.Body
	} else {
		probeBuf := make([]byte, 4096)
		n, err := io.ReadFull(req.Body, probeBuf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return nil, fmt.Errorf("failed to read content for probing: %w", err)
		}
		contentType = http.DetectContentType(probeBuf[:n])
		fullReader = io.MultiReader(bytes.NewReader(probeBuf[:n]), req.Body)
	}

	sseReq, err := withBucketDefaultSSE(req.Bucket, req.SSE)
	if err != nil {
		return nil, err
	}
	sse, err := setupSSEWrite(requestContext(req.Ctx), sseTarget{bucket: req.Bucket, key: req.Key}, sseReq)
	if err != nil {
		return nil, err
	}

	teeReader, etagFn := newMD5ETagReader(fullReader, req.BodyMD5)

	deferHash := req.DeferObjectHash && objectHashDeferrable(sse)
	ingest := storage.IngestObject
	if deferHash {
		defer hashBackfill.beginWrite()()
		ingest = storage.IngestObjectWithoutHash
	}

	ingested, err := ingest(teeReader, sse.encParams, storage.IngestGuard{Ctx: req.Ctx, Space: reservation})
	if errors.Is(err, diskspace.ErrInsufficientStorage) {
		return nil, ErrInsufficientStorage
	}
	if err != nil {
		return nil, fmt.Errorf("failed to chunk and hash object: %w", err)
	}
	defer storage.UnpinChunks(ingested.ChunkIDs)

	fileHash, size := ingested.ObjectHash, ingested.Size

	etag := etagFn()
	createdAt := time.Now().UnixMilli()

	metadata := &storage.Metadatas{
		Key:               req.Key,
		ETag:              etag,
		Size:              size,
		ContentType:       contentType,
		CreatedAt:         createdAt,
		ObjectHash:        fileHash,
		ChunkHashes:       ingested.ChunkIDs,
		ChunkSize:         int64(config.ChunkSize()),
		InlineID:          ingested.InlineID(),
		ChecksumAlgorithm: req.ChecksumAlgorithm,
		ChecksumValue:     req.ChecksumValue,

		ObjectLockMode:             req.ObjectLockMode,
		ObjectLockRetainUntilMilli: req.ObjectLockRetainUntilMilli,
		ObjectLockLegalHold:        req.ObjectLockLegalHold,

		Tags: req.Tags,

		ObjectHeaders: req.Headers,
	}
	sse.applyTo(metadata)

	if err := commitObjectWrite(objectWrite{bucket: req.Bucket, info: info, object: metadata, inline: ingested.Inline, conditions: req.Conditions, event: putEvent(req.Event), origin: req.Origin, replica: req.Replica}); err != nil {
		return nil, err
	}

	if deferHash {
		hashBackfill.enqueue(req.Bucket, metadata)
	}

	return &PutObjectResponse{
		Key:               req.Key,
		Filename:          pathutil.ExtractFilename(req.Key),
		ETag:              etag,
		Size:              size,
		ContentType:       contentType,
		CreatedAt:         metadata.CreatedAt,
		ObjectHash:        fileHash,
		VersionID:         metadata.VersionID,
		SSEResult:         sse.result(),
		ChecksumAlgorithm: req.ChecksumAlgorithm,
		ChecksumValue:     req.ChecksumValue,
	}, nil
}

func requestContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// spaceError tells a node short of free space apart from a drive set with too few drives online.
func spaceError(err error) error {
	if errors.Is(err, diskspace.ErrDrivesUnavailable) {
		return ErrDrivesUnavailable
	}
	return ErrInsufficientStorage
}
