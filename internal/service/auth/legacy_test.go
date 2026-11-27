package auth

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"

	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/testutil"
)

func encodeArgon(salt, hash []byte) string {
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(hash))
}

func seedLegacyToken(t *testing.T, bucket string, perms []string) (string, Token) {
	t.Helper()

	secret := "legacy-secret-value"
	id := deriveID(secret)

	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		t.Fatalf("rand: %v", err)
	}
	hash := argon2.IDKey([]byte(secret), salt, argonTime, argonMemory, argonThreads, argonKeyLen)

	tok := Token{ID: id, BucketName: bucket, TokenHash: encodeArgon(salt, hash), Permissions: perms}
	data, err := json.Marshal(tok)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := database.LocalStore().Put(tokenKey(id), data); err != nil {
		t.Fatalf("put: %v", err)
	}

	return id + "." + secret, tok
}

func storedHash(t *testing.T, id string) string {
	t.Helper()

	data, err := database.LocalStore().Get(tokenKey(id))
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	var tok Token
	if err := json.Unmarshal(data, &tok); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	return tok.TokenHash
}

func TestNewTokensUseSHA256Encoding(t *testing.T) {
	testutil.SetupDB(t)

	_, tok, err := CreateToken("b", []string{PermRead})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.HasPrefix(tok.TokenHash, sha256Prefix) {
		t.Fatalf("hash=%q want prefix %q", tok.TokenHash, sha256Prefix)
	}
}

func TestVerifyLegacyArgonToken(t *testing.T) {
	tests := []struct {
		name        string
		suffix      string
		bucket      string
		perm        string
		wantErr     error
		wantUpgrade bool
	}{
		{name: "valid secret upgrades hash", bucket: "lb", perm: PermRead, wantUpgrade: true},
		{name: "wrong secret rejected", suffix: "x", bucket: "lb", perm: PermRead, wantErr: ErrUnauthorized},
		{name: "wrong bucket rejected", bucket: "other", perm: PermRead, wantErr: ErrBucketMismatch},
		{name: "missing permission rejected", bucket: "lb", perm: PermDelete, wantErr: ErrNoPermission},
		{name: "wrong secret on wrong bucket hides scope", suffix: "x", bucket: "other", perm: PermRead, wantErr: ErrUnauthorized},
		{name: "wrong secret on missing permission hides scope", suffix: "x", bucket: "lb", perm: PermDelete, wantErr: ErrUnauthorized},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			raw, tok := seedLegacyToken(t, "lb", []string{PermRead})

			_, err := VerifyToken(raw+tt.suffix, tt.bucket, tt.perm)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v want=%v", err, tt.wantErr)
			}

			upgraded := strings.HasPrefix(storedHash(t, tok.ID), sha256Prefix)
			if upgraded != tt.wantUpgrade {
				t.Fatalf("upgraded=%v want=%v", upgraded, tt.wantUpgrade)
			}
			if tt.wantUpgrade {
				if _, err := VerifyToken(raw, "lb", PermRead); err != nil {
					t.Fatalf("verify after upgrade: %v", err)
				}
			}
		})
	}
}

func TestVerifyRejectsWrongSecretForSHA256Token(t *testing.T) {
	testutil.SetupDB(t)

	raw, _, err := CreateToken("b", []string{PermRead})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := VerifyToken(raw+"x", "b", PermRead); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err=%v want=ErrUnauthorized", err)
	}
}

func TestLegacyUpgradeDoesNotOverwriteConcurrentChange(t *testing.T) {
	tests := []struct {
		name       string
		interleave func(t *testing.T, tok Token)
		wantExists bool
		wantHash   string
	}{
		{
			name: "revoke during verification stays revoked",
			interleave: func(t *testing.T, tok Token) {
				if err := RevokeToken(tok.ID); err != nil {
					t.Fatalf("revoke: %v", err)
				}
			},
		},
		{
			name: "hash replaced during verification is kept",
			interleave: func(t *testing.T, tok Token) {
				replaced := tok
				replaced.TokenHash = encodeSHA256("rotated-secret")
				data, err := json.Marshal(replaced)
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				if err := database.LocalStore().Put(tokenKey(tok.ID), data); err != nil {
					t.Fatalf("put: %v", err)
				}
			},
			wantExists: true,
			wantHash:   encodeSHA256("rotated-secret"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			raw, tok := seedLegacyToken(t, "lb", []string{PermRead})

			original := verifyLegacySecret
			t.Cleanup(func() { verifyLegacySecret = original })
			verifyLegacySecret = func(encoded, secret string) error {
				tt.interleave(t, tok)
				return original(encoded, secret)
			}

			if _, err := VerifyToken(raw, "lb", PermRead); err != nil {
				t.Fatalf("verify: %v", err)
			}

			exists, err := database.LocalStore().Exist(tokenKey(tok.ID))
			if err != nil {
				t.Fatalf("exist: %v", err)
			}
			if exists != tt.wantExists {
				t.Fatalf("exists=%v want=%v", exists, tt.wantExists)
			}
			if tt.wantExists {
				if got := storedHash(t, tok.ID); got != tt.wantHash {
					t.Fatalf("hash=%q want %q", got, tt.wantHash)
				}
			}
		})
	}
}
