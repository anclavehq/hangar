package object

import (
	"crypto/cipher"
	"fmt"
	"io"
	"path/filepath"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/pkg/crypto"
)

type GetObjectRequest struct {
	Bucket    string
	Key       string
	VersionID string
	SSE       *SSERequest
}

type GetObjectResponse struct {
	Key         string
	Filename    string
	ContentType string
	Size        int64
	Reader      io.Reader
}

func GetObject(req *GetObjectRequest) (*GetObjectResponse, error) {
	var metadata *storage.Metadatas
	var err error
	if req.VersionID != "" {
		metadata, err = GetVersionMetadata(req.Bucket, req.Key, req.VersionID)
	} else {
		metadata, err = storage.GetMetadataFromBucket(req.Bucket, req.Key)
	}
	if err != nil {
		return nil, fmt.Errorf("object not found: %w", err)
	}
	if metadata.IsDeleteMarker {
		return nil, fmt.Errorf("object not found")
	}

	reader, err := newReaderFor(metadata, req.SSE, 0)
	if err != nil {
		return nil, err
	}

	return &GetObjectResponse{
		Key:         req.Key,
		Filename:    filepath.Base(metadata.Key),
		ContentType: metadata.ContentType,
		Size:        metadata.Size,
		Reader:      reader,
	}, nil
}

func newReaderFor(m *storage.Metadatas, sse *SSERequest, startIdx int) (*ChunkReader, error) {
	cr := NewChunkReaderAt(m, startIdx)

	key, err := ResolveReadKey(m, sse)
	if err != nil {
		return nil, err
	}
	if key == nil {
		return cr, nil
	}

	aead, err := crypto.NewAEAD(key)
	if err != nil {
		return nil, fmt.Errorf("init object cipher: %w", err)
	}
	cr.readKey = key
	cr.aead = aead

	return cr, nil
}

func GetMetadata(bucket, key string) (*storage.Metadatas, error) {
	return storage.GetMetadataFromBucket(bucket, key)
}

func GetVersionMetadata(bucket, key, versionID string) (*storage.Metadatas, error) {
	if versionID != NullVersionID {
		return storage.GetObjectVersion(bucket, key, versionID)
	}

	current, err := currentObject(bucket, key)
	if err != nil {
		return nil, err
	}
	return lookupVersion(bucket, key, versionID, current)
}

type ObjectVersionInfo struct {
	VersionID      string `json:"version_id"`
	Size           int64  `json:"size"`
	ETag           string `json:"etag"`
	ContentType    string `json:"content_type"`
	CreatedAt      int64  `json:"created_at"`
	IsDeleteMarker bool   `json:"is_delete_marker"`
	IsCurrent      bool   `json:"is_current"`
}

type ListVersionsResponse struct {
	Key      string              `json:"key"`
	Versions []ObjectVersionInfo `json:"versions"`
	Count    int                 `json:"count"`
}

func ListVersions(bucket, key string) (*ListVersionsResponse, error) {
	versions, err := storage.ListObjectVersions(bucket, key)
	if err != nil {
		return nil, err
	}
	cur, _ := storage.GetMetadataFromBucket(bucket, key)
	var curVid string
	if cur != nil {
		curVid = cur.VersionID
	}
	out := make([]ObjectVersionInfo, 0, len(versions))
	for _, v := range versions {
		out = append(out, ObjectVersionInfo{
			VersionID:      v.VersionID,
			Size:           v.Size,
			ETag:           v.ETag,
			ContentType:    v.ContentType,
			CreatedAt:      v.CreatedAt,
			IsDeleteMarker: v.IsDeleteMarker,
			IsCurrent:      curVid != "" && v.VersionID == curVid,
		})
	}
	return &ListVersionsResponse{Key: key, Versions: out, Count: len(out)}, nil
}

func NewChunkReaderAt(metadata *storage.Metadatas, startIdx int) *ChunkReader {
	chunkHashes := metadata.ChunkHashes
	if metadata.InlineID != "" {
		chunkHashes = []string{metadata.InlineID}
	}

	return &ChunkReader{
		metadata:            metadata,
		chunkHashes:         chunkHashes,
		configuredChunkSize: int64(config.ChunkSize()),
		currentIdx:          startIdx,
	}
}

func NewChunkReaderAtWithSSE(metadata *storage.Metadatas, startIdx int, sse *SSERequest) (*ChunkReader, error) {
	return newReaderFor(metadata, sse, startIdx)
}

func (cr *ChunkReader) SkipBytes(n int64) error {
	if n <= 0 {
		return nil
	}
	_, err := io.CopyN(io.Discard, cr, n)
	return err
}

type ChunkReader struct {
	metadata            *storage.Metadatas
	chunkHashes         []string
	configuredChunkSize int64
	currentIdx          int
	current             io.ReadCloser
	readKey             []byte
	aead                cipher.AEAD
	partAEADs           map[int]cipher.AEAD
}

func (cr *ChunkReader) Read(p []byte) (n int, err error) {
	for {
		if cr.current == nil {
			if cr.currentIdx >= len(cr.chunkHashes) {
				return 0, io.EOF
			}

			hash := cr.chunkHashes[cr.currentIdx]

			rc, openErr := cr.openChunk(hash)
			if openErr != nil {
				return 0, fmt.Errorf("failed to open chunk %s: %w", hash, openErr)
			}
			cr.current = rc
		}

		n, err = cr.current.Read(p)
		if err == io.EOF {
			closeErr := cr.current.Close()
			cr.current = nil
			cr.currentIdx++
			if closeErr != nil {
				return n, closeErr
			}
			if n > 0 {
				return n, nil
			}
			continue
		}
		return n, err
	}
}

func (cr *ChunkReader) ViewInline(fn func(plain []byte) error) (bool, error) {
	if cr.metadata.InlineID == "" || cr.currentIdx != 0 {
		return false, nil
	}

	if cr.aead == nil {
		return true, storage.ViewInline(cr.metadata.InlineID, fn)
	}

	aead, nonce, err := cr.chunkCipher()
	if err != nil {
		return true, err
	}

	plain, err := storage.ReadSealedInline(cr.metadata.InlineID, aead, nonce)
	if err != nil {
		return true, err
	}
	return true, fn(plain)
}

func (cr *ChunkReader) openChunk(id string) (io.ReadCloser, error) {
	isInline := cr.metadata.InlineID != ""

	if cr.aead == nil {
		if isInline {
			return storage.OpenInline(id)
		}
		return storage.OpenChunk(id)
	}

	aead, nonce, err := cr.chunkCipher()
	if err != nil {
		return nil, err
	}

	if isInline {
		return storage.OpenSealedInline(id, aead, nonce)
	}

	expectedLen := chunkPlainLength(cr.metadata, cr.currentIdx, cr.configuredChunkSize)
	return storage.OpenSealedChunk(id, aead, nonce, expectedLen)
}

func (cr *ChunkReader) chunkCipher() (cipher.AEAD, []byte, error) {
	part := chunkPartLookup(cr.metadata, cr.currentIdx)

	nonce, err := chunkNonce(cr.metadata, part, cr.currentIdx)
	if err != nil {
		return nil, nil, err
	}

	aead, err := cr.partAEAD(part)
	if err != nil {
		return nil, nil, err
	}
	return aead, nonce, nil
}

func (cr *ChunkReader) partAEAD(part chunkPart) (cipher.AEAD, error) {
	salt := partKeySalt(cr.metadata, part)
	if len(salt) == 0 {
		return cr.aead, nil
	}

	if aead, ok := cr.partAEADs[part.index]; ok {
		return aead, nil
	}

	key, err := crypto.DeriveKey(cr.readKey, salt, []byte(hkdfInfoPart))
	if err != nil {
		return nil, fmt.Errorf("derive part %d key: %w", part.number, err)
	}

	aead, err := crypto.NewAEAD(key)
	if err != nil {
		return nil, fmt.Errorf("init part %d cipher: %w", part.number, err)
	}

	if cr.partAEADs == nil {
		cr.partAEADs = map[int]cipher.AEAD{}
	}
	cr.partAEADs[part.index] = aead
	return aead, nil
}

func (cr *ChunkReader) Close() error {
	if cr.current != nil {
		err := cr.current.Close()
		cr.current = nil
		return err
	}
	return nil
}
