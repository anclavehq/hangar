package sse

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	DefaultKMSKeyID = "hangar-default"

	kmsKeyPrefix      = "ssekms:keys:"
	kmsAliasPrefix    = "alias/"
	kmsARNPrefix      = "arn:"
	kmsARNKeyPrefix   = "key/"
	kmsARNParts       = 6
	kmsKeyIDMaxLen    = 256
	kmsDescriptionMax = 8192
	defaultKMSKeySalt = "hangar-sse-kms-default"
	defaultKMSKeyInfo = "hangar-sse-kms-default-key"
)

var (
	ErrKMSKeyNotFound        = errors.New("kms key not found")
	ErrKMSKeyDisabled        = errors.New("kms key is disabled")
	ErrKMSKeyExists          = errors.New("kms key already exists")
	ErrKMSKeyIDInvalid       = errors.New("kms key id must be 1-256 characters of A-Z, a-z, 0-9, '/', '_' or '-' and must not start with alias/")
	ErrKMSDescriptionTooLong = errors.New("kms key description is too long")
)

var (
	kmsKeyIDPattern = regexp.MustCompile(`^[A-Za-z0-9/_-]+$`)
	kmsMu           sync.Mutex
)

type KMSKey struct {
	ID            string `json:"id"`
	Description   string `json:"description,omitempty"`
	CreatedAt     int64  `json:"created_at,omitempty"`
	Enabled       bool   `json:"enabled"`
	LatestVersion int64  `json:"latest_version,omitempty"`
}

type storedKMSKey struct {
	KMSKey
	Material []byte             `json:"material"`
	Versions []storedKMSVersion `json:"versions,omitempty"`
}

type storedKMSVersion struct {
	Version   int64  `json:"version"`
	Material  []byte `json:"material"`
	CreatedAt int64  `json:"created_at"`
}

const firstKMSKeyVersion int64 = 1

func (k *storedKMSKey) latestVersion() int64 {
	if len(k.Versions) == 0 {
		return firstKMSKeyVersion
	}
	return k.Versions[len(k.Versions)-1].Version
}

func (k *storedKMSKey) versionMaterial(version int64) ([]byte, error) {
	if version == firstKMSKeyVersion {
		return unwrapKeyBytes(k.Material)
	}

	for _, v := range k.Versions {
		if v.Version == version {
			return unwrapKeyBytes(v.Material)
		}
	}
	return nil, fmt.Errorf("%w: %s has no version %d", ErrKMSDecryptFailed, k.ID, version)
}

func (k *storedKMSKey) info() *KMSKey {
	out := k.KMSKey
	out.LatestVersion = k.latestVersion()
	return &out
}

func ValidateKMSKeyID(id string) error {
	if id == "" || len(id) > kmsKeyIDMaxLen || strings.HasPrefix(id, kmsAliasPrefix) || !kmsKeyIDPattern.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrKMSKeyIDInvalid, id)
	}
	return nil
}

func ParseKMSKeyReference(ref string) (string, error) {
	id := ref
	if strings.HasPrefix(ref, kmsARNPrefix) {
		parts := strings.SplitN(ref, ":", kmsARNParts)
		if len(parts) != kmsARNParts || parts[2] != "kms" {
			return "", fmt.Errorf("%w: %q", ErrKMSKeyIDInvalid, ref)
		}

		resource, isKey := strings.CutPrefix(parts[5], kmsARNKeyPrefix)
		if !isKey && !strings.HasPrefix(resource, kmsAliasPrefix) {
			return "", fmt.Errorf("%w: %q", ErrKMSKeyIDInvalid, ref)
		}
		id = resource
	}

	id = strings.TrimPrefix(id, kmsAliasPrefix)
	if err := ValidateKMSKeyID(id); err != nil {
		return "", err
	}
	return id, nil
}

func CreateKMSKey(id, description string) (*KMSKey, error) {
	if len(description) > kmsDescriptionMax {
		return nil, ErrKMSDescriptionTooLong
	}

	kmsMu.Lock()
	defer kmsMu.Unlock()

	if id == "" {
		generated, err := newKMSKeyID()
		if err != nil {
			return nil, err
		}
		id = generated
	}
	if err := ValidateKMSKeyID(id); err != nil {
		return nil, err
	}

	if _, err := loadKMSKey(id); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrKMSKeyExists, id)
	} else if !errors.Is(err, ErrKMSKeyNotFound) {
		return nil, err
	}

	material := make([]byte, crypto.KeySize)
	if _, err := rand.Read(material); err != nil {
		return nil, fmt.Errorf("kms key material rand: %w", err)
	}

	stored, err := createKMSKey(id, description, material)
	if err != nil {
		return nil, err
	}
	return stored.info(), nil
}

func ListKMSKeys() ([]KMSKey, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	iter, err := db.NewIteratorWithPrefix([]byte(kmsKeyPrefix))
	if err != nil {
		return nil, fmt.Errorf("list kms keys: %w", err)
	}
	defer iter.Close()

	out := []KMSKey{}
	for iter.First(); iter.Valid(); iter.Next() {
		var k storedKMSKey
		if err := json.Unmarshal(iter.Value(), &k); err != nil {
			return nil, fmt.Errorf("decode kms key %s: %w", iter.Key(), err)
		}
		out = append(out, *k.info())
	}
	return out, nil
}

func EnableKMSKey(id string) (*KMSKey, error) {
	return updateKMSKey(id, func(k *KMSKey) { k.Enabled = true })
}

func DisableKMSKey(id string) (*KMSKey, error) {
	return updateKMSKey(id, func(k *KMSKey) { k.Enabled = false })
}

func KMSKeyMaterial(id string) ([]byte, error) {
	k, err := usableKMSKey(id)
	if err != nil {
		return nil, err
	}
	return k.versionMaterial(firstKMSKeyVersion)
}

func RotateKMSKey(id string) (*KMSKey, error) {
	kmsMu.Lock()
	defer kmsMu.Unlock()

	k, err := loadOrCreateDefaultKMSKey(id)
	if err != nil {
		return nil, err
	}

	material := make([]byte, crypto.KeySize)
	if _, err := rand.Read(material); err != nil {
		return nil, fmt.Errorf("kms key material rand: %w", err)
	}

	wrapped, err := wrapKeyBytes(material)
	if err != nil {
		return nil, err
	}

	k.Versions = append(k.Versions, storedKMSVersion{Version: k.latestVersion() + 1, Material: wrapped, CreatedAt: time.Now().UnixMilli()})
	if err := putKMSKey(k); err != nil {
		return nil, err
	}
	return k.info(), nil
}

func usableKMSKey(id string) (*storedKMSKey, error) {
	k, err := loadKMSKey(id)
	if errors.Is(err, ErrKMSKeyNotFound) && id == DefaultKMSKeyID {
		k, err = ensureDefaultKMSKey()
	}
	if err != nil {
		return nil, err
	}

	if !k.Enabled {
		return nil, fmt.Errorf("%w: %s", ErrKMSKeyDisabled, id)
	}
	return k, nil
}

func ensureDefaultKMSKey() (*storedKMSKey, error) {
	kmsMu.Lock()
	defer kmsMu.Unlock()

	return loadOrCreateDefaultKMSKey(DefaultKMSKeyID)
}

func loadOrCreateDefaultKMSKey(id string) (*storedKMSKey, error) {
	k, err := loadKMSKey(id)
	if errors.Is(err, ErrKMSKeyNotFound) && id == DefaultKMSKeyID {
		return createDefaultKMSKey()
	}
	return k, err
}

func updateKMSKey(id string, apply func(*KMSKey)) (*KMSKey, error) {
	kmsMu.Lock()
	defer kmsMu.Unlock()

	k, err := loadKMSKey(id)
	if err != nil {
		return nil, err
	}

	apply(&k.KMSKey)
	if err := putKMSKey(k); err != nil {
		return nil, err
	}

	dataKeys.purge()
	return k.info(), nil
}

func createDefaultKMSKey() (*storedKMSKey, error) {
	master := config.MasterKey()
	if len(master) != crypto.KeySize {
		return nil, ErrKeyringMasterMissing
	}

	material, err := crypto.DeriveKey(master, []byte(defaultKMSKeySalt), []byte(defaultKMSKeyInfo))
	if err != nil {
		return nil, fmt.Errorf("derive default kms key: %w", err)
	}
	return createKMSKey(DefaultKMSKeyID, "Default key created on first aws:kms request", material)
}

func createKMSKey(id, description string, material []byte) (*storedKMSKey, error) {
	wrapped, err := wrapKeyBytes(material)
	if err != nil {
		return nil, err
	}

	k := &storedKMSKey{
		KMSKey:   KMSKey{ID: id, Description: description, CreatedAt: time.Now().UnixMilli(), Enabled: true},
		Material: wrapped,
	}
	if err := putKMSKey(k); err != nil {
		return nil, err
	}
	return k, nil
}

func putKMSKey(k *storedKMSKey) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	data, err := json.Marshal(k)
	if err != nil {
		return fmt.Errorf("encode kms key %s: %w", k.ID, err)
	}
	if err := db.Put([]byte(kmsKeyPrefix+k.ID), data); err != nil {
		return fmt.Errorf("store kms key %s: %w", k.ID, err)
	}
	return nil
}

func loadKMSKey(id string) (*storedKMSKey, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	data, err := db.Get([]byte(kmsKeyPrefix + id))
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrKMSKeyNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("load kms key %s: %w", id, err)
	}

	var k storedKMSKey
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, fmt.Errorf("decode kms key %s: %w", id, err)
	}
	return &k, nil
}

func newKMSKeyID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("kms key id rand: %w", err)
	}

	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
