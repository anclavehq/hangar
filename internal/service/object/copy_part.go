package object

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/storage"
)

type UploadPartCopyRequest struct {
	DstBucket  string
	DstKey     string
	UploadID   string
	PartNumber int

	SrcBucket  string
	SrcKey     string
	SrcVersion string

	SrcSSE *SSERequest
	DstSSE *SSERequest

	RangeStart int64
	RangeEnd   int64
	HasRange   bool

	Conditions CopyConditions
}

type UploadPartCopyResponse struct {
	PartNumber   int
	ETag         string
	Size         int64
	LastModified int64
	SrcVersionID string

	SSEResult
}

func UploadPartCopy(req *UploadPartCopyRequest) (*UploadPartCopyResponse, error) {
	if req.PartNumber < MinPartNumber || req.PartNumber > MaxPartNumber {
		return nil, ErrInvalidPartNumber
	}

	header, err := multipartHeaderFor(req.DstBucket, req.DstKey, req.UploadID)
	if err != nil {
		return nil, err
	}

	src, err := loadCopySource(&CopyObjectRequest{
		SrcBucket:  req.SrcBucket,
		SrcKey:     req.SrcKey,
		SrcVersion: req.SrcVersion,
	})
	if err != nil {
		return nil, err
	}

	if err := checkCopyConditions(src, req.Conditions); err != nil {
		return nil, err
	}

	start, length, rangeErr := resolveCopyRange(src.Size, req.HasRange, req.RangeStart, req.RangeEnd)
	if rangeErr != nil {
		return nil, rangeErr
	}

	if err := diskspace.Check(length); err != nil {
		return nil, spaceError(err)
	}

	pos := LocateChunk(src, start, int64(config.ChunkSize()))

	srcReader, err := newReaderFor(src, req.SrcSSE, pos.Index)
	if err != nil {
		return nil, err
	}

	if pos.Offset > 0 {
		if err := srcReader.SkipBytes(pos.Offset); err != nil {
			_ = srcReader.Close()
			return nil, fmt.Errorf("seek copy source: %w", err)
		}
	}

	var reader io.Reader = io.LimitReader(srcReader, length)

	encParams, keySalt, encErr := uploadPartEncryptParams(context.Background(), header, &UploadPartRequest{
		PartNumber: req.PartNumber,
		SSE:        req.DstSSE,
	})
	if encErr != nil {
		_ = srcReader.Close()
		return nil, encErr
	}

	teeReader, etagFn := newMD5ETagReader(reader, nil)

	chunks, size, chErr := storage.ChunkObject(teeReader, encParams)
	_ = srcReader.Close()
	if chErr != nil {
		return nil, fmt.Errorf("chunk part copy: %w", chErr)
	}

	defer storage.UnpinChunks(chunks)

	etag := etagFn()

	part := &storage.MultipartPart{
		PartNumber:  req.PartNumber,
		Size:        size,
		ETag:        etag,
		ChunkHashes: chunks,
		UploadedAt:  time.Now().UnixMilli(),
		ChunkSize:   int64(config.ChunkSize()),
	}
	if encParams != nil {
		part.SSENoncePrefix = encParams.NoncePrefix
		part.SSEKeySalt = keySalt
	}
	if err := storeUploadedPart(req.DstBucket, req.DstKey, req.UploadID, part); err != nil {
		return nil, err
	}

	return &UploadPartCopyResponse{
		PartNumber:   req.PartNumber,
		ETag:         etag,
		Size:         size,
		LastModified: src.CreatedAt,
		SrcVersionID: src.VersionID,
		SSEResult:    multipartSSEResult(header),
	}, nil
}

func resolveCopyRange(srcSize int64, hasRange bool, start, end int64) (int64, int64, error) {
	if !hasRange {
		return 0, srcSize, nil
	}
	if start < 0 || end < start || end >= srcSize {
		return 0, 0, fmt.Errorf("%w: bytes=%d-%d for a %d-byte source", ErrInvalidCopyRange, start, end, srcSize)
	}
	return start, end - start + 1, nil
}
