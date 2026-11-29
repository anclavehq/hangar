package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/cockroachdb/pebble"
	"github.com/sowahq/hangar/internal/database"
	"golang.org/x/crypto/argon2"
)

var (
	ErrUnauthorized   = errors.New("unauthorized")
	ErrInvalidToken   = errors.New("invalid token")
	ErrTokenNotFound  = errors.New("token not found")
	ErrBucketMismatch = errors.New("token does not match bucket")
	ErrNoPermission   = errors.New("missing required permission")

	ErrBucketRequired     = errors.New("bucket required")
	ErrPermissionRequired = errors.New("at least one permission required")
	ErrInvalidPermission  = errors.New("invalid permission")
)

const (
	PermRead   = "read"
	PermWrite  = "write"
	PermDelete = "delete"
	PermAdmin  = "admin"

	PermReplication = "replication"
)

const sha256Prefix = "sha256$"

const (
	argonTime    = 1
	argonMemory  = 64 * 1024
	argonThreads = 4
	argonKeyLen  = 32
)

var (
	tokenWriteMu       sync.Mutex
	verifyLegacySecret = verifyArgon
)

type Token struct {
	ID          string   `json:"id"`
	BucketName  string   `json:"bucket_name"`
	TokenHash   string   `json:"token_hash"`
	CreatedAt   int64    `json:"created_at"`
	Permissions []string `json:"permissions"`
}

func tokenKey(id string) []byte {
	return []byte("token:" + id)
}

func decodeArgon(encoded string) (salt, hash []byte, err error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 {
		return nil, nil, ErrInvalidToken
	}
	salt, err = base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return nil, nil, ErrInvalidToken
	}
	hash, err = base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return nil, nil, ErrInvalidToken
	}
	return salt, hash, nil
}

func encodeSHA256(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return sha256Prefix + base64.RawStdEncoding.EncodeToString(sum[:])
}

func verifySHA256(encoded, secret string) bool {
	want := encodeSHA256(secret)
	return subtle.ConstantTimeCompare([]byte(encoded), []byte(want)) == 1
}

func verifyArgon(encoded, secret string) error {
	salt, expected, err := decodeArgon(encoded)
	if err != nil {
		return ErrInvalidToken
	}
	got := argon2.IDKey([]byte(secret), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	if subtle.ConstantTimeCompare(got, expected) != 1 {
		return ErrUnauthorized
	}
	return nil
}

func upgradeLegacyHash(tok *Token, secret string) {
	db := database.LocalStore()
	if db == nil {
		return
	}

	tokenWriteMu.Lock()
	defer tokenWriteMu.Unlock()

	data, err := db.Get(tokenKey(tok.ID))
	if err != nil {
		if !errors.Is(err, pebble.ErrNotFound) {
			slog.Warn("re-read legacy token before upgrade", "token_id", tok.ID, "error", err)
		}
		return
	}

	var current Token
	if err := json.Unmarshal(data, &current); err != nil {
		slog.Warn("decode legacy token before upgrade", "token_id", tok.ID, "error", err)
		return
	}
	if current.TokenHash != tok.TokenHash {
		return
	}

	current.TokenHash = encodeSHA256(secret)
	upgraded, err := json.Marshal(&current)
	if err != nil {
		slog.Warn("re-encode legacy token hash", "token_id", tok.ID, "error", err)
		return
	}
	if err := db.Put(tokenKey(tok.ID), upgraded); err != nil {
		slog.Warn("store upgraded token hash", "token_id", tok.ID, "error", err)
	}
}

func deriveID(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	enc := base64.RawURLEncoding.EncodeToString(sum[:])
	if len(enc) < 12 {
		return enc
	}
	return enc[:12]
}

func CreateToken(bucket string, perms []string) (string, *Token, error) {
	if bucket == "" {
		return "", nil, ErrBucketRequired
	}
	if err := validatePerms(perms); err != nil {
		return "", nil, err
	}

	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", nil, fmt.Errorf("rand: %w", err)
	}
	secretStr := base64.RawURLEncoding.EncodeToString(secret)
	id := deriveID(secretStr)
	rawToken := id + "." + secretStr

	tok := &Token{
		ID:          id,
		BucketName:  bucket,
		TokenHash:   encodeSHA256(secretStr),
		CreatedAt:   nowUnixMilli(),
		Permissions: perms,
	}

	data, err := json.Marshal(tok)
	if err != nil {
		return "", nil, fmt.Errorf("marshal: %w", err)
	}
	db := database.LocalStore()
	if db == nil {
		return "", nil, fmt.Errorf("database not initialized")
	}

	tokenWriteMu.Lock()
	defer tokenWriteMu.Unlock()

	if err := db.Put(tokenKey(id), data); err != nil {
		return "", nil, fmt.Errorf("store token: %w", err)
	}
	return rawToken, tok, nil
}

func VerifyToken(rawToken, bucket, requiredPerm string) (*Token, error) {
	if rawToken == "" {
		return nil, ErrInvalidToken
	}
	dot := strings.IndexByte(rawToken, '.')
	if dot <= 0 || dot == len(rawToken)-1 {
		return nil, ErrInvalidToken
	}
	id := rawToken[:dot]
	secretStr := rawToken[dot+1:]

	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	data, err := db.Get(tokenKey(id))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrTokenNotFound
		}
		return nil, err
	}
	var tok Token
	if err := json.Unmarshal(data, &tok); err != nil {
		return nil, ErrInvalidToken
	}

	if strings.HasPrefix(tok.TokenHash, sha256Prefix) {
		if !verifySHA256(tok.TokenHash, secretStr) {
			return nil, ErrUnauthorized
		}
		if err := checkScope(&tok, bucket, requiredPerm); err != nil {
			return nil, err
		}
		return &tok, nil
	}

	if err := verifyLegacySecret(tok.TokenHash, secretStr); err != nil {
		return nil, err
	}
	if err := checkScope(&tok, bucket, requiredPerm); err != nil {
		return nil, err
	}
	upgradeLegacyHash(&tok, secretStr)

	return &tok, nil
}

func checkScope(tok *Token, bucket, requiredPerm string) error {
	if tok.BucketName != bucket {
		return ErrBucketMismatch
	}
	if requiredPerm != "" && !hasPerm(tok.Permissions, requiredPerm) {
		return ErrNoPermission
	}
	return nil
}

func hasPerm(perms []string, want string) bool {
	for _, p := range perms {
		if p == want || p == PermAdmin {
			return true
		}
	}
	return false
}

func RevokeToken(id string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	tokenWriteMu.Lock()
	defer tokenWriteMu.Unlock()

	exists, err := db.Exist(tokenKey(id))
	if err != nil {
		return err
	}
	if !exists {
		return ErrTokenNotFound
	}
	return db.Delete(tokenKey(id))
}

func ListTokens(bucket string) ([]Token, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	iter, err := db.NewIteratorWithPrefix([]byte("token:"))
	if err != nil {
		return nil, err
	}
	defer iter.Close()

	var out []Token
	for iter.First(); iter.Valid(); iter.Next() {
		var t Token
		if err := json.Unmarshal(iter.Value(), &t); err != nil {
			continue
		}
		if bucket != "" && t.BucketName != bucket {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}
