package sse

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	LocalBackendName = "local"

	localSealedFormat  byte = 1
	localSealedHeader       = 1 + 8
	localSealedAADInfo      = "hangar-kms-local-v1"
)

type LocalBackend struct {
	DefaultKey string
}

func (LocalBackend) Name() string { return LocalBackendName }

func (b LocalBackend) DefaultKeyID() string {
	if b.DefaultKey == "" {
		return DefaultKMSKeyID
	}
	return b.DefaultKey
}

func (LocalBackend) GenerateDataKey(_ context.Context, keyID string, encryptionContext []byte) (DataKey, error) {
	k, err := usableKMSKey(keyID)
	if err != nil {
		return DataKey{}, err
	}

	plaintext := make([]byte, crypto.KeySize)
	if _, err := rand.Read(plaintext); err != nil {
		return DataKey{}, fmt.Errorf("data key rand: %w", err)
	}

	version := k.latestVersion()
	sealed, err := sealLocalDataKey(k, version, plaintext, encryptionContext)
	if err != nil {
		return DataKey{}, err
	}
	return DataKey{Plaintext: plaintext, Sealed: sealed, Version: version}, nil
}

func (LocalBackend) Decrypt(_ context.Context, keyID string, sealed, encryptionContext []byte) ([]byte, error) {
	k, err := usableKMSKey(keyID)
	if err != nil {
		return nil, err
	}
	return openLocalDataKey(k, sealed, encryptionContext)
}

func (LocalBackend) Rewrap(_ context.Context, keyID string, sealed, encryptionContext []byte) (SealedKey, error) {
	k, err := usableKMSKey(keyID)
	if err != nil {
		return SealedKey{}, err
	}

	plaintext, err := openLocalDataKey(k, sealed, encryptionContext)
	if err != nil {
		return SealedKey{}, err
	}
	defer clear(plaintext)

	version := k.latestVersion()
	resealed, err := sealLocalDataKey(k, version, plaintext, encryptionContext)
	if err != nil {
		return SealedKey{}, err
	}
	return SealedKey{Sealed: resealed, Version: version}, nil
}

func (LocalBackend) CreateKey(_ context.Context, id, description string) (*KMSKey, error) {
	return CreateKMSKey(id, description)
}

func (LocalBackend) ListKeys(context.Context) ([]KMSKey, error) {
	return ListKMSKeys()
}

func (LocalBackend) KeyStatus(_ context.Context, id string) (*KMSKey, error) {
	k, err := loadKMSKey(id)
	if errors.Is(err, ErrKMSKeyNotFound) && id == DefaultKMSKeyID {
		k, err = ensureDefaultKMSKey()
	}
	if err != nil {
		return nil, err
	}
	return k.info(), nil
}

func (LocalBackend) RotateKey(_ context.Context, id string) (*KMSKey, error) {
	return RotateKMSKey(id)
}

func (LocalBackend) EnableKey(_ context.Context, id string) (*KMSKey, error) {
	return EnableKMSKey(id)
}

func (LocalBackend) DisableKey(_ context.Context, id string) (*KMSKey, error) {
	return DisableKMSKey(id)
}

func localDataKeyAAD(keyID string, version int64, encryptionContext []byte) []byte {
	aad := make([]byte, 0, len(localSealedAADInfo)+len(keyID)+len(encryptionContext)+10)
	aad = append(aad, localSealedAADInfo...)
	aad = append(aad, 0)
	aad = append(aad, keyID...)
	aad = append(aad, 0)
	aad = binary.BigEndian.AppendUint64(aad, uint64(version))
	return append(aad, encryptionContext...)
}

func sealLocalDataKey(k *storedKMSKey, version int64, plaintext, encryptionContext []byte) ([]byte, error) {
	material, err := k.versionMaterial(version)
	if err != nil {
		return nil, err
	}
	defer clear(material)

	blob, err := crypto.EnvelopeSeal(material, plaintext, localDataKeyAAD(k.ID, version, encryptionContext))
	if err != nil {
		return nil, fmt.Errorf("seal data key under %s v%d: %w", k.ID, version, err)
	}

	sealed := make([]byte, localSealedHeader, localSealedHeader+len(blob))
	sealed[0] = localSealedFormat
	binary.BigEndian.PutUint64(sealed[1:localSealedHeader], uint64(version))
	return append(sealed, blob...), nil
}

func localSealedVersion(sealed []byte) (int64, error) {
	if len(sealed) < localSealedHeader || sealed[0] != localSealedFormat {
		return 0, fmt.Errorf("%w: malformed sealed data key", ErrKMSDecryptFailed)
	}
	return int64(binary.BigEndian.Uint64(sealed[1:localSealedHeader])), nil
}

func openLocalDataKey(k *storedKMSKey, sealed, encryptionContext []byte) ([]byte, error) {
	version, err := localSealedVersion(sealed)
	if err != nil {
		return nil, err
	}

	material, err := k.versionMaterial(version)
	if err != nil {
		return nil, err
	}
	defer clear(material)

	plaintext, err := crypto.EnvelopeOpen(material, sealed[localSealedHeader:], localDataKeyAAD(k.ID, version, encryptionContext))
	if err != nil {
		return nil, fmt.Errorf("%w: %s v%d: %v", ErrKMSDecryptFailed, k.ID, version, err)
	}
	return plaintext, nil
}
