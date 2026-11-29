package auth

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/cockroachdb/pebble"
)

var (
	ErrS3KeyNotFound = errors.New("s3 key not found")
	ErrS3KeyExists   = errors.New("s3 key already exists")
)

const (
	accessKeyIDLen  = 20
	secretKeyBytes  = 30
	s3KeyPrefix     = "s3key:"
)

type S3Key struct {
	AccessKeyID    string   `json:"access_key_id"`
	SecretKey      string   `json:"secret_key"`
	Permissions    []string `json:"permissions"`
	Buckets        []string `json:"buckets"`
	CreatedAt      int64    `json:"created_at"`
	SecretWrapped  bool     `json:"secret_wrapped,omitempty"`
	BucketsRevoked bool     `json:"buckets_revoked,omitempty"`
}

var s3KeyWriteMu sync.Mutex

func storeS3Key(db *database.PebbleDB, key *S3Key) error {
	storedSecret, wrapped := wrapSecret(key.SecretKey)
	stored := *key
	stored.SecretKey = storedSecret
	stored.SecretWrapped = wrapped

	data, err := json.Marshal(&stored)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	if err := db.Put(s3KeyKey(key.AccessKeyID), data); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

func s3KeyKey(id string) []byte {
	return []byte(s3KeyPrefix + id)
}

func generateAccessKeyID() (string, error) {
	raw := make([]byte, 13)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	if len(enc) < accessKeyIDLen {
		return "", fmt.Errorf("access key id too short")
	}
	return enc[:accessKeyIDLen], nil
}

func generateSecretKey() (string, error) {
	raw := make([]byte, secretKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}

func validatePerms(perms []string) error {
	return validatePermsAmong(perms, PermRead, PermWrite, PermDelete, PermAdmin)
}

func validateS3KeyPerms(perms []string) error {
	return validatePermsAmong(perms, PermRead, PermWrite, PermDelete, PermAdmin, PermReplication)
}

func validatePermsAmong(perms []string, allowed ...string) error {
	if len(perms) == 0 {
		return ErrPermissionRequired
	}
	for _, p := range perms {
		if !slices.Contains(allowed, p) {
			return fmt.Errorf("%w: %s", ErrInvalidPermission, p)
		}
	}
	return nil
}

func CreateS3Key(perms, buckets []string) (*S3Key, error) {
	if err := validateS3KeyPerms(perms); err != nil {
		return nil, err
	}
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	id, err := generateAccessKeyID()
	if err != nil {
		return nil, fmt.Errorf("gen access key: %w", err)
	}
	secret, err := generateSecretKey()
	if err != nil {
		return nil, fmt.Errorf("gen secret: %w", err)
	}

	if buckets == nil {
		buckets = []string{}
	}
	key := &S3Key{
		AccessKeyID: id,
		SecretKey:   secret,
		Permissions: perms,
		Buckets:     buckets,
		CreatedAt:   nowUnixMilli(),
	}
	if err := storeS3Key(db, key); err != nil {
		return nil, err
	}
	return key, nil
}

func UpdateS3Key(id string, perms, buckets []string) (*S3Key, error) {
	if err := validateS3KeyPerms(perms); err != nil {
		return nil, err
	}

	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	s3KeyWriteMu.Lock()
	defer s3KeyWriteMu.Unlock()

	key, err := GetS3Key(id)
	if err != nil {
		return nil, err
	}

	if buckets == nil {
		buckets = []string{}
	}

	key.Permissions = perms
	key.Buckets = buckets
	key.BucketsRevoked = false

	if err := storeS3Key(db, key); err != nil {
		return nil, err
	}

	return key, nil
}

func GetS3Key(id string) (*S3Key, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	decoded, err := cachedS3Keys.Get(db, s3KeyKey(id), decodeS3Key)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, ErrS3KeyNotFound
	}
	if err == nil && !bytes.Equal(decoded.master, config.MasterKey()) {
		decoded, err = loadS3Key(db, id)
	}
	if err != nil {
		return nil, fmt.Errorf("load s3 key %s: %w", id, err)
	}

	k := decoded.key
	k.Permissions = slices.Clone(k.Permissions)
	k.Buckets = slices.Clone(k.Buckets)
	return &k, nil
}

type decodedS3Key struct {
	key    S3Key
	master []byte
}

var cachedS3Keys = database.NewRecordCache[decodedS3Key]()

func loadS3Key(db *database.PebbleDB, id string) (decodedS3Key, error) {
	data, err := db.Get(s3KeyKey(id))
	if err != nil {
		return decodedS3Key{}, err
	}
	return decodeS3Key(data)
}

func decodeS3Key(data []byte) (decodedS3Key, error) {
	decoded := decodedS3Key{master: config.MasterKey()}
	if err := json.Unmarshal(data, &decoded.key); err != nil {
		return decoded, fmt.Errorf("unmarshal: %w", err)
	}

	if decoded.key.SecretWrapped {
		plain, err := unwrapSecret(decoded.key.SecretKey)
		if err != nil {
			return decoded, err
		}
		decoded.key.SecretKey = plain
		decoded.key.SecretWrapped = false
	}
	return decoded, nil
}

func RevokeS3Key(id string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	s3KeyWriteMu.Lock()
	defer s3KeyWriteMu.Unlock()

	exists, err := db.Exist(s3KeyKey(id))
	if err != nil {
		return err
	}
	if !exists {
		return ErrS3KeyNotFound
	}
	return db.Delete(s3KeyKey(id))
}

func ListS3Keys() ([]S3Key, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	iter, err := db.NewIteratorWithPrefix([]byte(s3KeyPrefix))
	if err != nil {
		return nil, err
	}
	defer iter.Close()

	out := []S3Key{}
	for iter.First(); iter.Valid(); iter.Next() {
		var k S3Key
		if err := json.Unmarshal(iter.Value(), &k); err != nil {
			continue
		}
		if k.SecretWrapped {
			if plain, err := unwrapSecret(k.SecretKey); err == nil {
				k.SecretKey = plain
			} else {
				k.SecretKey = ""
			}
			k.SecretWrapped = false
		}
		out = append(out, k)
	}
	return out, nil
}

func (k *S3Key) AllowsBucket(bucket string) bool {
	if k.BucketsRevoked {
		return false
	}
	if len(k.Buckets) == 0 {
		return true
	}
	for _, b := range k.Buckets {
		if b == bucket {
			return true
		}
	}
	return false
}

func (k *S3Key) HasPermission(perm string) bool {
	return hasPerm(k.Permissions, perm)
}
