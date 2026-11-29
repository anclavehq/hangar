package object

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/sse"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/pkg/crypto"
)

const (
	SSEAlgoNone = ""
	SSEAlgoS3   = "AES256"
	SSEAlgoC    = "AES256-C"
	SSEAlgoKMS  = "aws:kms"

	hkdfInfoS3   = "hangar-sse-s3"
	hkdfInfoKMS  = "hangar-sse-kms"
	hkdfInfoC    = "hangar-sse-c"
	hkdfInfoPart = "hangar-sse-part"

	partKeySaltLen = 16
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
	ErrSSEContextInvalid         = errors.New("sse encryption context must be a base64-encoded JSON object")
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

func resolveSSEKey(id string) ([]byte, error) {
	master, err := sse.KeyBytes(id)
	if err != nil || len(master) == 0 {
		if bsErr := sse.Bootstrap(config.MasterKey()); bsErr != nil {
			return nil, ErrSSEMasterKeyMissing
		}
		master, err = sse.KeyBytes(id)
		if err != nil || len(master) == 0 {
			return nil, ErrSSEMasterKeyMissing
		}
	}
	return master, nil
}

func kmsError(err error) error {
	if errors.Is(err, sse.ErrKeyringMasterMissing) {
		return ErrSSEMasterKeyMissing
	}
	return err
}

func resolveKMSKey(id string) ([]byte, error) {
	material, err := sse.KMSKeyMaterial(id)
	if err != nil {
		return nil, kmsError(err)
	}
	return material, nil
}

func newSSEKMSParams(req *SSERequest) (*ssePutCtx, error) {
	id, material, err := sse.ResolveKMSKeyForWrite(req.KMSKeyID)
	if err != nil {
		return nil, kmsError(err)
	}

	salt := make([]byte, crypto.SaltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("salt rand: %w", err)
	}

	noncePrefix := make([]byte, crypto.NoncePrefixLen)
	if _, err := rand.Read(noncePrefix); err != nil {
		return nil, fmt.Errorf("nonce rand: %w", err)
	}

	key, err := crypto.DeriveKey(material, salt, []byte(hkdfInfoKMS))
	if err != nil {
		return nil, fmt.Errorf("derive kms object key: %w", err)
	}

	return &ssePutCtx{
		algo:             SSEAlgoKMS,
		salt:             salt,
		noncePrefix:      noncePrefix,
		keyID:            id,
		context:          req.Context,
		bucketKeyEnabled: req.BucketKeyEnabled,
		encParams:        &storage.EncryptParams{Key: key, NoncePrefix: noncePrefix, PartNumber: 1},
	}, nil
}

type sseS3Params struct {
	key, salt, noncePrefix []byte
	keyID                  string
}

func newSSES3Params() (*sseS3Params, error) {
	id, master, err := sse.ActiveKey()
	if err != nil {
		if bsErr := sse.Bootstrap(config.MasterKey()); bsErr != nil {
			return nil, ErrSSEMasterKeyMissing
		}
		id, master, err = sse.ActiveKey()
		if err != nil || len(master) == 0 {
			return nil, ErrSSEMasterKeyMissing
		}
	}
	if len(master) == 0 {
		return nil, ErrSSEMasterKeyMissing
	}

	salt := make([]byte, crypto.SaltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("salt rand: %w", err)
	}

	noncePrefix := make([]byte, crypto.NoncePrefixLen)
	if _, err := rand.Read(noncePrefix); err != nil {
		return nil, fmt.Errorf("nonce rand: %w", err)
	}

	key, err := crypto.DeriveKey(master, salt, []byte(hkdfInfoS3))
	if err != nil {
		return nil, fmt.Errorf("derive: %w", err)
	}

	return &sseS3Params{key: key, salt: salt, noncePrefix: noncePrefix, keyID: id}, nil
}

func NewSSEParams(req *SSERequest) (key []byte, salt, noncePrefix []byte, customerMD5 string, err error) {
	switch req.Algorithm {
	case SSEAlgoNone:
		return nil, nil, nil, "", nil

	case SSEAlgoS3:
		p, err := newSSES3Params()
		if err != nil {
			return nil, nil, nil, "", err
		}
		return p.key, p.salt, p.noncePrefix, "", nil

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
}

func setupSSEWrite(req *SSERequest) (*ssePutCtx, error) {
	if req == nil || req.Algorithm == SSEAlgoNone {
		return &ssePutCtx{algo: SSEAlgoNone}, nil
	}

	switch req.Algorithm {
	case SSEAlgoS3:
		p, err := newSSES3Params()
		if err != nil {
			return nil, err
		}
		return &ssePutCtx{
			algo:        SSEAlgoS3,
			salt:        p.salt,
			noncePrefix: p.noncePrefix,
			keyID:       p.keyID,
			encParams:   &storage.EncryptParams{Key: p.key, NoncePrefix: p.noncePrefix, PartNumber: 1},
		}, nil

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

	case SSEAlgoKMS:
		return newSSEKMSParams(req)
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

	case SSEAlgoS3:
		if req != nil && req.Algorithm == SSEAlgoC {
			return nil, ErrSSECustomerForS3Object
		}

		master, err := resolveSSEKey(m.SSEKeyID)
		if err != nil {
			return nil, err
		}

		return crypto.DeriveKey(master, m.SSESalt, []byte(hkdfInfoS3))

	case SSEAlgoKMS:
		if req != nil && req.Algorithm == SSEAlgoC {
			return nil, ErrSSECustomerForS3Object
		}

		material, err := resolveKMSKey(m.SSEKeyID)
		if err != nil {
			return nil, err
		}

		return crypto.DeriveKey(material, m.SSESalt, []byte(hkdfInfoKMS))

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

func uploadPartEncryptParams(h *storage.MultipartHeader, req *UploadPartRequest) (*storage.EncryptParams, []byte, error) {
	if h.SSEAlgorithm == SSEAlgoNone {
		return nil, nil, nil
	}

	uploadKey, err := uploadPartKey(h, req)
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

func uploadPartKey(h *storage.MultipartHeader, req *UploadPartRequest) ([]byte, error) {
	switch h.SSEAlgorithm {
	case SSEAlgoS3:
		master, err := resolveSSEKey(h.SSEKeyID)
		if err != nil {
			return nil, err
		}
		key, err := crypto.DeriveKey(master, h.SSESalt, []byte(hkdfInfoS3))
		if err != nil {
			return nil, fmt.Errorf("derive: %w", err)
		}
		return key, nil

	case SSEAlgoKMS:
		material, err := resolveKMSKey(h.SSEKeyID)
		if err != nil {
			return nil, err
		}
		key, err := crypto.DeriveKey(material, h.SSESalt, []byte(hkdfInfoKMS))
		if err != nil {
			return nil, fmt.Errorf("derive: %w", err)
		}
		return key, nil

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
