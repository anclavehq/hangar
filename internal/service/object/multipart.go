package object

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"sort"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/diskspace"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/metrics"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/pkg/pathutil"
)

const (
	MinPartNumber = 1
	MaxPartNumber = 10000

	uploadLockStripes = 64
)

var uploadLocks [uploadLockStripes]sync.Mutex

func lockUpload(uploadID string) func() {
	h := fnv.New32a()
	h.Write([]byte(uploadID))
	mu := &uploadLocks[h.Sum32()%uploadLockStripes]
	mu.Lock()
	return mu.Unlock
}

func multipartHeaderFor(bucket, key, uploadID string) (*storage.MultipartHeader, error) {
	header, err := storage.FindMultipartHeader(bucket, key, uploadID)
	if err != nil {
		if errors.Is(err, storage.ErrMultipartNotFound) {
			return nil, ErrMultipartNotFound
		}
		return nil, err
	}
	return header, nil
}

func storeUploadedPart(bucket, key, uploadID string, part *storage.MultipartPart) error {
	unlock := lockUpload(uploadID)
	defer unlock()

	header, err := multipartHeaderFor(bucket, key, uploadID)
	if err != nil {
		return err
	}
	if err := storage.StoreMultipartPart(bucket, header.Key, uploadID, part); err != nil {
		return fmt.Errorf("failed to store part %d of upload %s: %w", part.PartNumber, uploadID, err)
	}
	return nil
}

var (
	ErrInvalidPartNumber = errors.New("invalid part number")
	ErrMultipartNotFound = errors.New("multipart upload not found")
	ErrNoPartsToComplete = errors.New("no parts to complete")
	ErrPartMissing       = errors.New("part missing")
	ErrInvalidPartOrder  = errors.New("part numbers must be in ascending order")
	ErrPartETagMismatch  = errors.New("part etag mismatch")
	ErrCompleteQuotaFail = errors.New("quota exceeded on complete")
)

type InitiateMultipartRequest struct {
	Bucket            string
	Key               string
	ContentType       string
	SSE               *SSERequest
	Headers           storage.ObjectHeaders
	Tags              []storage.Tag
	ChecksumAlgorithm string

	ObjectLockMode             string
	ObjectLockRetainUntilMilli int64
	ObjectLockLegalHold        bool
}

type InitiateMultipartResponse struct {
	Bucket   string `json:"bucket"`
	Key      string `json:"key"`
	UploadID string `json:"upload_id"`
	SSEResult
}

func newUploadID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf[:]), nil
}

func InitiateMultipart(req *InitiateMultipartRequest) (*InitiateMultipartResponse, error) {
	if _, err := bucket.GetBucket(req.Bucket); err != nil {
		return nil, err
	}
	uploadID, err := newUploadID()
	if err != nil {
		return nil, fmt.Errorf("failed to generate upload id: %w", err)
	}
	h := &storage.MultipartHeader{
		UploadID:          uploadID,
		Bucket:            req.Bucket,
		Key:               req.Key,
		ContentType:       req.ContentType,
		CreatedAt:         time.Now().UnixMilli(),
		ChecksumAlgorithm: req.ChecksumAlgorithm,

		ObjectLockMode:             req.ObjectLockMode,
		ObjectLockRetainUntilMilli: req.ObjectLockRetainUntilMilli,
		ObjectLockLegalHold:        req.ObjectLockLegalHold,

		Tags:          req.Tags,
		ObjectHeaders: req.Headers,
	}

	sseReq, err := withBucketDefaultSSE(req.Bucket, req.SSE)
	if err != nil {
		return nil, err
	}
	if sseReq != nil && sseReq.Algorithm != SSEAlgoNone {
		setup, sErr := setupSSEWrite(context.Background(), sseTarget{bucket: req.Bucket, key: req.Key}, sseReq)
		if sErr != nil {
			return nil, sErr
		}
		setup.applyToMultipart(h)
	}

	if err := storage.StoreMultipartHeader(h); err != nil {
		return nil, err
	}

	metrics.MultipartInflightInc()

	return &InitiateMultipartResponse{
		Bucket:    req.Bucket,
		Key:       req.Key,
		UploadID:  uploadID,
		SSEResult: multipartSSEResult(h),
	}, nil
}

type UploadPartRequest struct {
	Bucket     string
	Key        string
	UploadID   string
	PartNumber int
	Body       io.Reader
	SSE        *SSERequest

	ContentLength int64
	BodyMD5       func() []byte

	ChecksumAlgorithm string
	ChecksumValue     string
}

type UploadPartResponse struct {
	PartNumber int    `json:"part_number"`
	ETag       string `json:"etag"`
	Size       int64  `json:"size"`

	ChecksumAlgorithm string `json:"checksum_algorithm,omitempty"`
	ChecksumValue     string `json:"checksum_value,omitempty"`

	SSEResult
}

func UploadPart(req *UploadPartRequest) (*UploadPartResponse, error) {
	if req.PartNumber < MinPartNumber || req.PartNumber > MaxPartNumber {
		return nil, ErrInvalidPartNumber
	}

	if err := diskspace.Check(req.ContentLength); err != nil {
		return nil, spaceError(err)
	}

	header, err := multipartHeaderFor(req.Bucket, req.Key, req.UploadID)
	if err != nil {
		return nil, err
	}

	encParams, keySalt, encErr := uploadPartEncryptParams(context.Background(), header, req)
	if encErr != nil {
		return nil, encErr
	}

	teeReader, etagFn := newMD5ETagReader(req.Body, req.BodyMD5)

	chunks, size, err := storage.ChunkObject(teeReader, encParams)
	if err != nil {
		return nil, fmt.Errorf("failed to chunk part: %w", err)
	}
	defer storage.UnpinChunks(chunks)

	etag := etagFn()

	part := &storage.MultipartPart{
		PartNumber:        req.PartNumber,
		Size:              size,
		ETag:              etag,
		ChunkHashes:       chunks,
		UploadedAt:        time.Now().UnixMilli(),
		ChunkSize:         int64(config.ChunkSize()),
		ChecksumAlgorithm: req.ChecksumAlgorithm,
		ChecksumValue:     req.ChecksumValue,
	}
	if encParams != nil {
		part.SSENoncePrefix = encParams.NoncePrefix
		part.SSEKeySalt = keySalt
	}
	if err := storeUploadedPart(req.Bucket, req.Key, req.UploadID, part); err != nil {
		return nil, err
	}

	return &UploadPartResponse{
		PartNumber:        req.PartNumber,
		ETag:              etag,
		Size:              size,
		ChecksumAlgorithm: req.ChecksumAlgorithm,
		ChecksumValue:     req.ChecksumValue,
		SSEResult:         multipartSSEResult(header),
	}, nil
}

type CompleteMultipartRequest struct {
	Bucket        string
	Key           string
	UploadID      string
	Parts         []int
	ExpectedETags map[int]string
	Conditions    WriteConditions
	Origin        events.OriginSource
	Replica       *ReplicaSource
}

func CompleteMultipart(req *CompleteMultipartRequest) (*PutObjectResponse, error) {
	unlock := lockUpload(req.UploadID)
	defer unlock()

	header, err := multipartHeaderFor(req.Bucket, req.Key, req.UploadID)
	if err != nil {
		return nil, err
	}

	available, err := storage.ListMultipartParts(req.Bucket, header.Key, req.UploadID)
	if err != nil {
		return nil, err
	}
	if len(available) == 0 {
		return nil, ErrNoPartsToComplete
	}

	byNum := make(map[int]*storage.MultipartPart, len(available))
	for _, p := range available {
		byNum[p.PartNumber] = p
	}

	var ordered []*storage.MultipartPart
	if len(req.Parts) == 0 {
		nums := make([]int, 0, len(available))
		for _, p := range available {
			nums = append(nums, p.PartNumber)
		}
		sort.Ints(nums)
		for _, n := range nums {
			ordered = append(ordered, byNum[n])
		}
	} else {
		prev := 0
		for _, n := range req.Parts {
			if n <= prev {
				return nil, fmt.Errorf("%w: %d after %d", ErrInvalidPartOrder, n, prev)
			}
			prev = n

			p, ok := byNum[n]
			if !ok {
				return nil, fmt.Errorf("%w: %d", ErrPartMissing, n)
			}

			if want, has := req.ExpectedETags[n]; has {
				if stripETagQuotes(want) != stripETagQuotes(p.ETag) {
					return nil, fmt.Errorf("%w: part %d", ErrPartETagMismatch, n)
				}
			}

			ordered = append(ordered, p)
		}
	}

	var totalSize int64
	var allChunks []string
	var partNumbers []int
	var partChunkCounts []int
	var partETags []string
	var partSizes []int64
	var partNoncePrefixes [][]byte
	var partKeySalts [][]byte
	hasPartKeySalts := false
	for _, p := range ordered {
		totalSize += p.Size
		allChunks = append(allChunks, p.ChunkHashes...)
		partNumbers = append(partNumbers, p.PartNumber)
		partChunkCounts = append(partChunkCounts, len(p.ChunkHashes))
		partETags = append(partETags, p.ETag)
		partSizes = append(partSizes, p.Size)
		partNoncePrefixes = append(partNoncePrefixes, partNoncePrefix(header, p))
		partKeySalts = append(partKeySalts, p.SSEKeySalt)
		hasPartKeySalts = hasPartKeySalts || len(p.SSEKeySalt) > 0
	}

	info, _ := bucket.GetBucket(req.Bucket)
	quotaEnabled := info != nil && (info.MaxBytes > 0 || info.MaxObjects > 0)
	if quotaEnabled {
		curBytes, curObjects, usageErr := bucket.GetUsage(req.Bucket)
		if usageErr != nil {
			return nil, fmt.Errorf("failed to get usage: %w", usageErr)
		}
		if info.MaxBytes > 0 && curBytes+totalSize > info.MaxBytes {
			return nil, ErrCompleteQuotaFail
		}
		if info.MaxObjects > 0 && curObjects+1 > info.MaxObjects {
			return nil, ErrCompleteQuotaFail
		}
	}

	finalETag, etagErr := combineMD5PartETags(partETags)
	if etagErr != nil {
		return nil, etagErr
	}

	combinedHash := stripETagQuotes(finalETag)
	createdAt := time.Now().UnixMilli()

	contentType := header.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	metadata := &storage.Metadatas{
		Key:               req.Key,
		ETag:              finalETag,
		Size:              totalSize,
		ContentType:       contentType,
		CreatedAt:         createdAt,
		ObjectHash:        combinedHash,
		ChunkHashes:       allChunks,
		PartSizes:         partSizes,
		ChunkSize:         commonPartChunkSize(ordered),
		SSEAlgorithm:      header.SSEAlgorithm,
		SSECustomerKeyMD5: header.SSECustomerKeyMD5,
		SSESalt:           header.SSESalt,
		SSENoncePrefix:    header.SSENoncePrefix,
		SSEKeyID:          header.SSEKeyID,
		ChecksumAlgorithm: header.ChecksumAlgorithm,
		ChecksumValue:     multipartChecksum(header.ChecksumAlgorithm, ordered),

		ObjectLockMode:             header.ObjectLockMode,
		ObjectLockRetainUntilMilli: header.ObjectLockRetainUntilMilli,
		ObjectLockLegalHold:        header.ObjectLockLegalHold,

		SSEContext:          header.SSEContext,
		SSEBucketKeyEnabled: header.SSEBucketKeyEnabled,
		SSESealedKey:        header.SSESealedKey,
		SSEKeyVersion:       header.SSEKeyVersion,
		SSEKeyCheck:         header.SSEKeyCheck,

		Tags:          header.Tags,
		ObjectHeaders: header.ObjectHeaders,
	}

	if header.SSEAlgorithm != SSEAlgoNone {
		metadata.SSEPartNumbers = partNumbers
		metadata.SSEPartChunkCounts = partChunkCounts
		metadata.SSEPartNoncePrefixes = partNoncePrefixes
		if hasPartKeySalts {
			metadata.SSEPartKeySalts = partKeySalts
		}
	}

	write := objectWrite{bucket: req.Bucket, info: info, object: metadata, conditions: req.Conditions, completedUpload: &storage.UploadRef{Key: header.Key, UploadID: req.UploadID}, event: events.ObjectCreatedCompleteMultipartUpload, origin: req.Origin, replica: req.Replica}
	if err := commitObjectWrite(write); err != nil {
		return nil, fmt.Errorf("complete multipart upload %s: %w", req.UploadID, err)
	}

	metrics.MultipartInflightDec()

	return &PutObjectResponse{
		Key:         req.Key,
		Filename:    pathutil.ExtractFilename(req.Key),
		ETag:        finalETag,
		Size:        totalSize,
		ContentType: metadata.ContentType,
		CreatedAt:   createdAt,
		ObjectHash:  combinedHash,
		VersionID:   metadata.VersionID,
		SSEResult:   multipartSSEResult(header),

		ChecksumAlgorithm: metadata.ChecksumAlgorithm,
		ChecksumValue:     metadata.ChecksumValue,
	}, nil
}

func partNoncePrefix(header *storage.MultipartHeader, part *storage.MultipartPart) []byte {
	if len(part.SSENoncePrefix) > 0 {
		return part.SSENoncePrefix
	}
	return header.SSENoncePrefix
}

func commonPartChunkSize(parts []*storage.MultipartPart) int64 {
	if len(parts) == 0 {
		return 0
	}

	size := parts[0].ChunkSize
	for _, p := range parts[1:] {
		if p.ChunkSize != size {
			return 0
		}
	}
	return size
}

type AbortMultipartRequest struct {
	Bucket   string
	Key      string
	UploadID string
}

func AbortMultipart(req *AbortMultipartRequest) error {
	unlock := lockUpload(req.UploadID)
	defer unlock()

	header, err := multipartHeaderFor(req.Bucket, req.Key, req.UploadID)
	if err != nil {
		return err
	}
	if _, err := storage.DeleteMultipart(req.Bucket, header.Key, req.UploadID); err != nil {
		return err
	}

	metrics.MultipartInflightDec()

	return nil
}

type ListMultipartPartsResponse struct {
	Bucket   string                  `json:"bucket"`
	Key      string                  `json:"key"`
	UploadID string                  `json:"upload_id"`
	Parts    []storage.MultipartPart `json:"parts"`
	Count    int                     `json:"count"`
}

func ListPartsService(bucket, key, uploadID string) (*ListMultipartPartsResponse, error) {
	header, err := multipartHeaderFor(bucket, key, uploadID)
	if err != nil {
		return nil, err
	}
	parts, err := storage.ListMultipartParts(bucket, header.Key, uploadID)
	if err != nil {
		return nil, err
	}
	out := make([]storage.MultipartPart, 0, len(parts))
	for _, p := range parts {
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].PartNumber < out[j].PartNumber })
	return &ListMultipartPartsResponse{Bucket: bucket, Key: key, UploadID: uploadID, Parts: out, Count: len(out)}, nil
}
