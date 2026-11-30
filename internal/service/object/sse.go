package object

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	SSEAlgoNone = ""
	SSEAlgoS3   = "AES256"
	SSEAlgoC    = "AES256-C"
	SSEAlgoKMS  = "aws:kms"

	hkdfInfoC    = "hangar-sse-c"
	hkdfInfoPart = "hangar-sse-part"

	partKeySaltLen = 16

	objectARNContextKey = "aws:s3:arn"
	objectARNPrefix     = "arn:aws:s3:::"
	keyCheckAADInfo     = "hangar-sse-key-check-v1"
)

var partNoncePrefixSource = randomNoncePrefix

func randomNoncePrefix() ([]byte, error) {
	prefix := make([]byte, crypto.NoncePrefixLen)
	if _, err := rand.Read(prefix); err != nil {
		return nil, fmt.Errorf("part nonce rand: %w", err)
	}
	return prefix, nil
}

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

var (
	ErrSSEMasterKeyMissing       = errors.New("sse-s3 disabled: master key not configured")
	ErrSSECustomerKeyRequired    = errors.New("sse-c headers required")
	ErrSSECustomerKeyInvalid     = errors.New("sse-c key invalid")
	ErrSSECustomerKeyMD5Mismatch = errors.New("sse-c key md5 mismatch")
	ErrSSEAlgorithmInvalid       = errors.New("sse algorithm invalid")
	ErrSSECustomerOnUnencrypted  = errors.New("sse-c headers provided for unencrypted object")
	ErrSSECustomerForS3Object    = errors.New("sse-c headers provided for sse-s3 object")
	ErrSSEKMSKeyNotFound         = sse.ErrKMSKeyNotFound
	ErrSSEKMSKeyDisabled         = sse.ErrKMSKeyDisabled
	ErrSSEKMSKeyIDInvalid        = sse.ErrKMSKeyIDInvalid
	ErrSSEKMSUnavailable         = sse.ErrKMSUnavailable
	ErrSSEContextInvalid         = errors.New("sse encryption context must be a base64-encoded JSON object")
	ErrSSEDataKeyMismatch        = errors.New("sse data key does not open for this object")
	ErrSSEObjectLocationUnknown  = errors.New("sse object read without its bucket")
)

type SSERequest struct {
	Algorithm      string
	CustomerKey    []byte
	CustomerKeyMD5 string

	KMSKeyID         string
	Context          string
	BucketKeyEnabled bool
}

type SSEResult struct {
	SSEAlgorithm        string `json:"sse_algorithm,omitempty"`
	SSECustomerMD5      string `json:"sse_customer_md5,omitempty"`
	SSEKMSKeyID         string `json:"sse_kms_key_id,omitempty"`
	SSEContext          string `json:"sse_context,omitempty"`
	SSEBucketKeyEnabled bool   `json:"sse_bucket_key_enabled,omitempty"`
}

func SSEResultOf(m *storage.Metadatas) SSEResult {
	return SSEResult{
		SSEAlgorithm:        m.SSEAlgorithm,
		SSECustomerMD5:      m.SSECustomerKeyMD5,
		SSEKMSKeyID:         kmsKeyIDFor(m.SSEAlgorithm, m.SSEKeyID),
		SSEContext:          m.SSEContext,
		SSEBucketKeyEnabled: m.SSEBucketKeyEnabled,
	}
}

func multipartSSEResult(h *storage.MultipartHeader) SSEResult {
	return SSEResult{
		SSEAlgorithm:        h.SSEAlgorithm,
		SSECustomerMD5:      h.SSECustomerKeyMD5,
		SSEKMSKeyID:         kmsKeyIDFor(h.SSEAlgorithm, h.SSEKeyID),
		SSEContext:          h.SSEContext,
		SSEBucketKeyEnabled: h.SSEBucketKeyEnabled,
	}
}

func kmsKeyIDFor(algo, keyID string) string {
	if algo != SSEAlgoKMS {
		return ""
	}
	return keyID
}

func ParseCustomerKey(b64Key, md5Header string) ([]byte, string, error) {
	if b64Key == "" || md5Header == "" {
		return nil, "", ErrSSECustomerKeyRequired
	}

	key, err := base64.StdEncoding.DecodeString(b64Key)
	if err != nil || len(key) != 32 {
		return nil, "", ErrSSECustomerKeyInvalid
	}

	sum := md5.Sum(key)
	expected := base64.StdEncoding.EncodeToString(sum[:])
	if !constantTimeEqual(expected, md5Header) {
		return nil, "", ErrSSECustomerKeyMD5Mismatch
	}

	return key, md5Header, nil
}

func kmsError(err error) error {
	switch {
	case errors.Is(err, sse.ErrKeyringMasterMissing):
		return ErrSSEMasterKeyMissing
	case errors.Is(err, sse.ErrKMSDecryptFailed):
		return fmt.Errorf("%w: %v", ErrSSEDataKeyMismatch, err)
	}
	return err
}

func encryptionContext(bucketName, key, userContext string) ([]byte, error) {
	pairs := map[string]string{}
	if userContext != "" {
		decoded, err := base64.StdEncoding.DecodeString(userContext)
		if err != nil {
			return nil, ErrSSEContextInvalid
		}
		if err := json.Unmarshal(decoded, &pairs); err != nil || pairs == nil {
			return nil, ErrSSEContextInvalid
		}
	}

	pairs[objectARNContextKey] = objectARNPrefix + bucketName + "/" + key

	canonical, err := json.Marshal(pairs)
	if err != nil {
		return nil, fmt.Errorf("encode encryption context: %w", err)
	}
	return canonical, nil
}

func keyCheckAAD(encCtx []byte) []byte {
	aad := make([]byte, 0, len(keyCheckAADInfo)+1+len(encCtx))
	aad = append(aad, keyCheckAADInfo...)
	aad = append(aad, 0)
	return append(aad, encCtx...)
}

type sseTarget struct {
	bucket string
	key    string
}

func newEnvelopeParams(ctx context.Context, target sseTarget, req *SSERequest) (*ssePutCtx, error) {
	keyID, userContext := "", ""
	if req.Algorithm == SSEAlgoKMS {
		keyID, userContext = req.KMSKeyID, req.Context
	}

	encCtx, err := encryptionContext(target.bucket, target.key, userContext)
	if err != nil {
		return nil, err
	}

	dk, resolvedID, err := sse.GenerateDataKey(ctx, keyID, encCtx)
	if err != nil {
		return nil, kmsError(err)
	}

	keyCheck, err := crypto.EnvelopeSeal(dk.Plaintext, nil, keyCheckAAD(encCtx))
	if err != nil {
		return nil, fmt.Errorf("seal key check: %w", err)
	}

	noncePrefix := make([]byte, crypto.NoncePrefixLen)
	if _, err := rand.Read(noncePrefix); err != nil {
		return nil, fmt.Errorf("nonce rand: %w", err)
	}

	p := &ssePutCtx{
		algo:        req.Algorithm,
		noncePrefix: noncePrefix,
		keyID:       resolvedID,
		sealedKey:   dk.Sealed,
		keyVersion:  dk.Version,
		keyCheck:    keyCheck,
		encParams:   &storage.EncryptParams{Key: dk.Plaintext, NoncePrefix: noncePrefix, PartNumber: 1},
	}
	if req.Algorithm == SSEAlgoKMS {
		p.context = req.Context
		p.bucketKeyEnabled = req.BucketKeyEnabled
	}
	return p, nil
}

type envelopeKey struct {
	bucket    string
	key       string
	versionID string
	uploadID  string
	keyID     string
	sealed    []byte
	check     []byte
	userCtx   string
}

func openEnvelopeKey(ctx context.Context, e envelopeKey) ([]byte, error) {
	if e.bucket == "" {
		return nil, ErrSSEObjectLocationUnknown
	}

	encCtx, err := encryptionContext(e.bucket, e.key, e.userCtx)
	if err != nil {
		return nil, err
	}

	dek, err := sse.OpenDataKey(ctx, e.keyID, e.sealed, encCtx)
	if err != nil {
		err = kmsError(err)
		if errors.Is(err, ErrSSEDataKeyMismatch) {
			logTamperedKey(e)
		}
		return nil, err
	}

	if _, err := crypto.EnvelopeOpen(dek, e.check, keyCheckAAD(encCtx)); err != nil {
		logTamperedKey(e)
		return nil, fmt.Errorf("%w: %s/%s", ErrSSEDataKeyMismatch, e.bucket, e.key)
	}
	return dek, nil
}

func logTamperedKey(e envelopeKey) {
	log.Error().
		Str("bucket", e.bucket).
		Str("key", e.key).
		Str("version_id", e.versionID).
		Str("upload_id", e.uploadID).
		Str("kms_key_id", e.keyID).
		Msg("object tampered: its sealed data key does not open for this bucket, key and encryption context")
}

func metadataEnvelopeKey(m *storage.Metadatas) envelopeKey {
	return envelopeKey{bucket: m.Bucket, key: m.Key, versionID: m.VersionID, keyID: m.SSEKeyID, sealed: m.SSESealedKey, check: m.SSEKeyCheck, userCtx: m.SSEContext}
}

func multipartEnvelopeKey(h *storage.MultipartHeader) envelopeKey {
	return envelopeKey{bucket: h.Bucket, key: h.Key, uploadID: h.UploadID, keyID: h.SSEKeyID, sealed: h.SSESealedKey, check: h.SSEKeyCheck, userCtx: h.SSEContext}
}

func NewSSEParams(req *SSERequest) (key []byte, salt, noncePrefix []byte, customerMD5 string, err error) {
	switch req.Algorithm {
	case SSEAlgoNone:
		return nil, nil, nil, "", nil

	case SSEAlgoC:
		if len(req.CustomerKey) != crypto.KeySize {
			return nil, nil, nil, "", ErrSSECustomerKeyInvalid
		}

		salt = make([]byte, crypto.SaltSize)
		if _, err = rand.Read(salt); err != nil {
			return nil, nil, nil, "", fmt.Errorf("salt rand: %w", err)
		}

		noncePrefix = make([]byte, crypto.NoncePrefixLen)
		if _, err = rand.Read(noncePrefix); err != nil {
			return nil, nil, nil, "", fmt.Errorf("nonce rand: %w", err)
		}

		key, err = crypto.DeriveKey(req.CustomerKey, salt, []byte(hkdfInfoC))
		if err != nil {
			return nil, nil, nil, "", fmt.Errorf("derive: %w", err)
		}

		return key, salt, noncePrefix, req.CustomerKeyMD5, nil
	}

	return nil, nil, nil, "", ErrSSEAlgorithmInvalid
}

type ssePutCtx struct {
	algo           string
	salt           []byte
	noncePrefix    []byte
	customerKeyMD5 string
	keyID          string
	encParams      *storage.EncryptParams

	sealedKey  []byte
	keyVersion int64
	keyCheck   []byte

	context          string
	bucketKeyEnabled bool
}

func (p *ssePutCtx) result() SSEResult {
	return SSEResult{
		SSEAlgorithm:        p.algo,
		SSECustomerMD5:      p.customerKeyMD5,
		SSEKMSKeyID:         kmsKeyIDFor(p.algo, p.keyID),
		SSEContext:          p.context,
		SSEBucketKeyEnabled: p.bucketKeyEnabled,
	}
}

func (p *ssePutCtx) applyTo(m *storage.Metadatas) {
	m.SSEAlgorithm = p.algo
	m.SSECustomerKeyMD5 = p.customerKeyMD5
	m.SSESalt = p.salt
	m.SSENoncePrefix = p.noncePrefix
	m.SSEKeyID = p.keyID
	m.SSEContext = p.context
	m.SSEBucketKeyEnabled = p.bucketKeyEnabled
	m.SSESealedKey = p.sealedKey
	m.SSEKeyVersion = p.keyVersion
	m.SSEKeyCheck = p.keyCheck
}

func (p *ssePutCtx) applyToMultipart(h *storage.MultipartHeader) {
	h.SSEAlgorithm = p.algo
	h.SSECustomerKeyMD5 = p.customerKeyMD5
	h.SSESalt = p.salt
	h.SSENoncePrefix = p.noncePrefix
	h.SSEKeyID = p.keyID
	h.SSEContext = p.context
	h.SSEBucketKeyEnabled = p.bucketKeyEnabled
	h.SSESealedKey = p.sealedKey
	h.SSEKeyVersion = p.keyVersion
	h.SSEKeyCheck = p.keyCheck
}

func setupSSEWrite(ctx context.Context, target sseTarget, req *SSERequest) (*ssePutCtx, error) {
	if req == nil || req.Algorithm == SSEAlgoNone {
		return &ssePutCtx{algo: SSEAlgoNone}, nil
	}

	switch req.Algorithm {
	case SSEAlgoS3, SSEAlgoKMS:
		return newEnvelopeParams(ctx, target, req)

	case SSEAlgoC:
		key, salt, np, md5sum, err := NewSSEParams(req)
		if err != nil {
			return nil, err
		}
		return &ssePutCtx{
			algo:           SSEAlgoC,
			salt:           salt,
			noncePrefix:    np,
			customerKeyMD5: md5sum,
			encParams:      &storage.EncryptParams{Key: key, NoncePrefix: np, PartNumber: 1},
		}, nil
	}

	return nil, ErrSSEAlgorithmInvalid
}

func ResolveReadKey(m *storage.Metadatas, req *SSERequest) ([]byte, error) {
	switch m.SSEAlgorithm {
	case SSEAlgoNone:
		if req != nil && req.Algorithm == SSEAlgoC {
			return nil, ErrSSECustomerOnUnencrypted
		}
		return nil, nil

	case SSEAlgoS3, SSEAlgoKMS:
		if req != nil && req.Algorithm == SSEAlgoC {
			return nil, ErrSSECustomerForS3Object
		}

		if len(m.SSESealedKey) == 0 {
			return legacyObjectKey(m.SSEAlgorithm, m.SSEKeyID, m.SSESalt)
		}
		return openEnvelopeKey(context.Background(), metadataEnvelopeKey(m))

	case SSEAlgoC:
		if req == nil || req.Algorithm != SSEAlgoC {
			return nil, ErrSSECustomerKeyRequired
		}
		if !constantTimeEqual(req.CustomerKeyMD5, m.SSECustomerKeyMD5) {
			return nil, ErrSSECustomerKeyMD5Mismatch
		}
		if len(req.CustomerKey) != crypto.KeySize {
			return nil, ErrSSECustomerKeyInvalid
		}

		if len(m.SSESalt) == 0 {
			key := make([]byte, crypto.KeySize)
			copy(key, req.CustomerKey)
			return key, nil
		}

		return crypto.DeriveKey(req.CustomerKey, m.SSESalt, []byte(hkdfInfoC))
	}

	return nil, ErrSSEAlgorithmInvalid
}

func uploadPartEncryptParams(ctx context.Context, h *storage.MultipartHeader, req *UploadPartRequest) (*storage.EncryptParams, []byte, error) {
	if h.SSEAlgorithm == SSEAlgoNone {
		return nil, nil, nil
	}

	uploadKey, err := uploadPartKey(ctx, h, req)
	if err != nil {
		return nil, nil, err
	}

	keySalt := make([]byte, partKeySaltLen)
	if _, err := rand.Read(keySalt); err != nil {
		return nil, nil, fmt.Errorf("part key salt rand: %w", err)
	}

	key, err := crypto.DeriveKey(uploadKey, keySalt, []byte(hkdfInfoPart))
	if err != nil {
		return nil, nil, fmt.Errorf("derive part %d key: %w", req.PartNumber, err)
	}

	noncePrefix, err := partNoncePrefixSource()
	if err != nil {
		return nil, nil, err
	}

	return &storage.EncryptParams{Key: key, NoncePrefix: noncePrefix, PartNumber: uint16(req.PartNumber)}, keySalt, nil
}

func uploadPartKey(ctx context.Context, h *storage.MultipartHeader, req *UploadPartRequest) ([]byte, error) {
	switch h.SSEAlgorithm {
	case SSEAlgoS3, SSEAlgoKMS:
		if len(h.SSESealedKey) == 0 {
			key, err := legacyObjectKey(h.SSEAlgorithm, h.SSEKeyID, h.SSESalt)
			if err != nil {
				return nil, fmt.Errorf("upload key for %s: %w", h.UploadID, err)
			}
			return key, nil
		}
		return openEnvelopeKey(ctx, multipartEnvelopeKey(h))

	case SSEAlgoC:
		if req.SSE == nil || req.SSE.Algorithm != SSEAlgoC {
			return nil, ErrSSECustomerKeyRequired
		}
		if !constantTimeEqual(req.SSE.CustomerKeyMD5, h.SSECustomerKeyMD5) {
			return nil, ErrSSECustomerKeyMD5Mismatch
		}

		if len(h.SSESalt) == 0 {
			key := make([]byte, crypto.KeySize)
			copy(key, req.SSE.CustomerKey)
			return key, nil
		}

		key, err := crypto.DeriveKey(req.SSE.CustomerKey, h.SSESalt, []byte(hkdfInfoC))
		if err != nil {
			return nil, fmt.Errorf("derive: %w", err)
		}
		return key, nil
	}

	return nil, ErrSSEAlgorithmInvalid
}

type chunkPart struct {
	index      int
	number     uint16
	localIndex uint64
}

func chunkPartLookup(m *storage.Metadatas, globalIdx int) chunkPart {
	if len(m.SSEPartChunkCounts) == 0 {
		return chunkPart{index: 0, number: 1, localIndex: uint64(globalIdx)}
	}

	remaining := globalIdx
	for i, count := range m.SSEPartChunkCounts {
		if remaining < count {
			return chunkPart{index: i, number: uint16(m.SSEPartNumbers[i]), localIndex: uint64(remaining)}
		}
		remaining -= count
	}

	last := len(m.SSEPartChunkCounts) - 1
	return chunkPart{index: last, number: uint16(m.SSEPartNumbers[last]), localIndex: uint64(remaining)}
}

func chunkNonce(m *storage.Metadatas, part chunkPart, globalIdx int) ([]byte, error) {
	prefix := m.SSENoncePrefix
	if len(m.SSEPartNoncePrefixes) == len(m.SSEPartChunkCounts) && part.index < len(m.SSEPartNoncePrefixes) {
		prefix = m.SSEPartNoncePrefixes[part.index]
	}

	nonce, err := crypto.ChunkNonce(prefix, storage.ChunkNonceIdx(part.number, part.localIndex))
	if err != nil {
		return nil, fmt.Errorf("chunk %d nonce: %w", globalIdx, err)
	}
	return nonce, nil
}

func partKeySalt(m *storage.Metadatas, part chunkPart) []byte {
	if len(m.SSEPartKeySalts) != len(m.SSEPartChunkCounts) || part.index >= len(m.SSEPartKeySalts) {
		return nil
	}
	return m.SSEPartKeySalts[part.index]
}
