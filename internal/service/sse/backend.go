package sse

import (
	"context"
	"errors"
	"sync"
)

var (
	ErrKMSUnavailable          = errors.New("kms backend unavailable")
	ErrKMSOperationUnsupported = errors.New("kms operation not supported by this backend")
	ErrKMSDecryptFailed        = errors.New("kms could not open the data key")
)

type DataKey struct {
	Plaintext []byte
	Sealed    []byte
	Version   int64
}

type SealedKey struct {
	Sealed  []byte
	Version int64
}

type Backend interface {
	Name() string
	DefaultKeyID() string

	GenerateDataKey(ctx context.Context, keyID string, encryptionContext []byte) (DataKey, error)
	Decrypt(ctx context.Context, keyID string, sealed, encryptionContext []byte) ([]byte, error)
	Rewrap(ctx context.Context, keyID string, sealed, encryptionContext []byte) (SealedKey, error)

	CreateKey(ctx context.Context, id, description string) (*KMSKey, error)
	ListKeys(ctx context.Context) ([]KMSKey, error)
	KeyStatus(ctx context.Context, id string) (*KMSKey, error)
	RotateKey(ctx context.Context, id string) (*KMSKey, error)
	EnableKey(ctx context.Context, id string) (*KMSKey, error)
	DisableKey(ctx context.Context, id string) (*KMSKey, error)
}

var (
	backendMu sync.RWMutex
	installed Backend
)

func Install(b Backend) {
	backendMu.Lock()
	installed = b
	backendMu.Unlock()

	dataKeys.purge()
}

func ActiveBackend() Backend {
	backendMu.RLock()
	defer backendMu.RUnlock()

	if installed == nil {
		return LocalBackend{}
	}
	return installed
}

func GenerateDataKey(ctx context.Context, keyID string, encryptionContext []byte) (DataKey, string, error) {
	b := ActiveBackend()
	if keyID == "" {
		keyID = b.DefaultKeyID()
	}

	dk, err := b.GenerateDataKey(ctx, keyID, encryptionContext)
	if err != nil {
		return DataKey{}, keyID, err
	}
	dataKeys.put(dataKeyCacheKey(keyID, dk.Sealed, encryptionContext), dk.Plaintext)
	return dk, keyID, nil
}

func OpenDataKey(ctx context.Context, keyID string, sealed, encryptionContext []byte) ([]byte, error) {
	cacheKey := dataKeyCacheKey(keyID, sealed, encryptionContext)
	if plain, ok := dataKeys.get(cacheKey); ok {
		return plain, nil
	}

	plain, err := ActiveBackend().Decrypt(ctx, keyID, sealed, encryptionContext)
	if err != nil {
		return nil, err
	}
	dataKeys.put(cacheKey, plain)
	return plain, nil
}

func RewrapDataKey(ctx context.Context, keyID string, sealed, encryptionContext []byte) (SealedKey, error) {
	return ActiveBackend().Rewrap(ctx, keyID, sealed, encryptionContext)
}

func DefaultKeyID() string {
	return ActiveBackend().DefaultKeyID()
}

func CreateKey(ctx context.Context, id, description string) (*KMSKey, error) {
	return ActiveBackend().CreateKey(ctx, id, description)
}

func ListKeys(ctx context.Context) ([]KMSKey, error) {
	return ActiveBackend().ListKeys(ctx)
}

func KeyStatus(ctx context.Context, id string) (*KMSKey, error) {
	return ActiveBackend().KeyStatus(ctx, id)
}

func RotateKey(ctx context.Context, id string) (*KMSKey, error) {
	return ActiveBackend().RotateKey(ctx, id)
}

func EnableKey(ctx context.Context, id string) (*KMSKey, error) {
	return ActiveBackend().EnableKey(ctx, id)
}

func DisableKey(ctx context.Context, id string) (*KMSKey, error) {
	return ActiveBackend().DisableKey(ctx, id)
}
