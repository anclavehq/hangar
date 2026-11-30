package sse

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
)

var (
	ErrKMSUnavailable          = errors.New("kms backend unavailable")
	ErrKMSOperationUnsupported = errors.New("kms operation not supported by this backend")
	ErrKMSDecryptFailed        = errors.New("kms could not open the data key")
	ErrKMSPermissionDenied     = errors.New("kms backend rejected the configured credentials")
)

const kmsFailureLogInterval = 10 * time.Second

var (
	lastKMSFailureLog   atomic.Int64
	suppressedKMSErrors atomic.Int64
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
		return DataKey{}, keyID, reportKMSFailure(b, "generate data key", keyID, err)
	}
	dataKeys.put(dataKeyCacheKey(keyID, dk.Sealed, encryptionContext), dk.Plaintext)
	return dk, keyID, nil
}

func OpenDataKey(ctx context.Context, keyID string, sealed, encryptionContext []byte) ([]byte, error) {
	cacheKey := dataKeyCacheKey(keyID, sealed, encryptionContext)
	if plain, ok := dataKeys.get(cacheKey); ok {
		return plain, nil
	}

	b := ActiveBackend()
	plain, err := b.Decrypt(ctx, keyID, sealed, encryptionContext)
	if err != nil {
		return nil, reportKMSFailure(b, "decrypt data key", keyID, err)
	}
	dataKeys.put(cacheKey, plain)
	return plain, nil
}

func RewrapDataKey(ctx context.Context, keyID string, sealed, encryptionContext []byte) (SealedKey, error) {
	b := ActiveBackend()
	sk, err := b.Rewrap(ctx, keyID, sealed, encryptionContext)
	return sk, reportKMSFailure(b, "rewrap data key", keyID, err)
}

func DefaultKeyID() string {
	return ActiveBackend().DefaultKeyID()
}

func CreateKey(ctx context.Context, id, description string) (*KMSKey, error) {
	b := ActiveBackend()
	key, err := b.CreateKey(ctx, id, description)
	return key, reportKMSFailure(b, "create key", id, err)
}

func ListKeys(ctx context.Context) ([]KMSKey, error) {
	b := ActiveBackend()
	keys, err := b.ListKeys(ctx)
	return keys, reportKMSFailure(b, "list keys", "", err)
}

func KeyStatus(ctx context.Context, id string) (*KMSKey, error) {
	b := ActiveBackend()
	key, err := b.KeyStatus(ctx, id)
	return key, reportKMSFailure(b, "describe key", id, err)
}

func RotateKey(ctx context.Context, id string) (*KMSKey, error) {
	b := ActiveBackend()
	key, err := b.RotateKey(ctx, id)
	return key, reportKMSFailure(b, "rotate key", id, err)
}

func EnableKey(ctx context.Context, id string) (*KMSKey, error) {
	b := ActiveBackend()
	key, err := b.EnableKey(ctx, id)
	return key, reportKMSFailure(b, "enable key", id, err)
}

func DisableKey(ctx context.Context, id string) (*KMSKey, error) {
	b := ActiveBackend()
	key, err := b.DisableKey(ctx, id)
	return key, reportKMSFailure(b, "disable key", id, err)
}

func reportKMSFailure(b Backend, op, keyID string, err error) error {
	if !errors.Is(err, ErrKMSUnavailable) {
		return err
	}

	now := time.Now().UnixNano()
	last := lastKMSFailureLog.Load()
	if now-last < int64(kmsFailureLogInterval) || !lastKMSFailureLog.CompareAndSwap(last, now) {
		suppressedKMSErrors.Add(1)
		return err
	}

	msg := "kms backend unreachable"
	if errors.Is(err, ErrKMSPermissionDenied) {
		msg = "kms backend rejected the configured credentials"
	}
	log.Warn().
		Str("backend", b.Name()).
		Str("operation", op).
		Str("kms_key_id", keyID).
		Int64("suppressed_since_last", suppressedKMSErrors.Swap(0)).
		Err(err).
		Msg(msg)
	return err
}
