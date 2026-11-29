package sse

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestLocalBackendDataKeys(t *testing.T) {
	ctx := context.Background()
	encCtx := []byte(`{"aws:s3:arn":"arn:aws:s3:::b/k"}`)

	tests := []struct {
		name    string
		run     func(t *testing.T, b LocalBackend, dk DataKey) error
		wantErr error
	}{
		{name: "decrypt round trip", run: func(t *testing.T, b LocalBackend, dk DataKey) error {
			plain, err := b.Decrypt(ctx, "app", dk.Sealed, encCtx)
			if err == nil && !bytes.Equal(plain, dk.Plaintext) {
				t.Fatal("decrypted data key differs")
			}
			return err
		}},
		{name: "context mismatch", wantErr: ErrKMSDecryptFailed, run: func(t *testing.T, b LocalBackend, dk DataKey) error {
			_, err := b.Decrypt(ctx, "app", dk.Sealed, []byte(`{"aws:s3:arn":"arn:aws:s3:::b/other"}`))
			return err
		}},
		{name: "other key", wantErr: ErrKMSDecryptFailed, run: func(t *testing.T, b LocalBackend, dk DataKey) error {
			if _, err := CreateKMSKey("other", ""); err != nil {
				t.Fatalf("create: %v", err)
			}
			_, err := b.Decrypt(ctx, "other", dk.Sealed, encCtx)
			return err
		}},
		{name: "truncated", wantErr: ErrKMSDecryptFailed, run: func(t *testing.T, b LocalBackend, dk DataKey) error {
			_, err := b.Decrypt(ctx, "app", dk.Sealed[:5], encCtx)
			return err
		}},
		{name: "disabled key", wantErr: ErrKMSKeyDisabled, run: func(t *testing.T, b LocalBackend, dk DataKey) error {
			if _, err := DisableKMSKey("app"); err != nil {
				t.Fatalf("disable: %v", err)
			}
			_, err := b.Decrypt(ctx, "app", dk.Sealed, encCtx)
			return err
		}},
		{name: "rotate then rewrap", run: func(t *testing.T, b LocalBackend, dk DataKey) error {
			rotated, err := b.RotateKey(ctx, "app")
			if err != nil {
				return err
			}
			if rotated.LatestVersion != 2 {
				t.Fatalf("latest=%d want 2", rotated.LatestVersion)
			}

			old, err := b.Decrypt(ctx, "app", dk.Sealed, encCtx)
			if err != nil || !bytes.Equal(old, dk.Plaintext) {
				t.Fatalf("version 1 seal unreadable after rotation: %v", err)
			}

			next, err := b.GenerateDataKey(ctx, "app", encCtx)
			if err != nil || next.Version != 2 {
				t.Fatalf("new seal version=%d err=%v", next.Version, err)
			}

			rewrapped, err := b.Rewrap(ctx, "app", dk.Sealed, encCtx)
			if err != nil {
				return err
			}
			if rewrapped.Version != 2 || bytes.Equal(rewrapped.Sealed, dk.Sealed) {
				t.Fatalf("rewrap version=%d", rewrapped.Version)
			}
			plain, err := b.Decrypt(ctx, "app", rewrapped.Sealed, encCtx)
			if err == nil && !bytes.Equal(plain, dk.Plaintext) {
				t.Fatal("rewrap changed the data key")
			}
			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupKMS(t)
			if _, err := CreateKMSKey("app", ""); err != nil {
				t.Fatalf("create: %v", err)
			}

			b := LocalBackend{}
			dk, err := b.GenerateDataKey(ctx, "app", encCtx)
			if err != nil {
				t.Fatalf("generate: %v", err)
			}
			if dk.Version != 1 || len(dk.Plaintext) != 32 || bytes.Contains(dk.Sealed, dk.Plaintext) {
				t.Fatalf("data key version=%d len=%d", dk.Version, len(dk.Plaintext))
			}

			if err := tt.run(t, b, dk); !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v want %v", err, tt.wantErr)
			}
		})
	}
}

func TestLocalBackendDefaultKey(t *testing.T) {
	setupKMS(t)
	ctx := context.Background()

	if id := (LocalBackend{}).DefaultKeyID(); id != DefaultKMSKeyID {
		t.Fatalf("default=%q", id)
	}
	if id := (LocalBackend{DefaultKey: "custom"}).DefaultKeyID(); id != "custom" {
		t.Fatalf("configured default=%q", id)
	}

	rotated, err := LocalBackend{}.RotateKey(ctx, DefaultKMSKeyID)
	if err != nil {
		t.Fatalf("rotate a default key never used: %v", err)
	}
	if rotated.LatestVersion != 2 {
		t.Fatalf("latest=%d want 2", rotated.LatestVersion)
	}

	if _, err := (LocalBackend{}).GenerateDataKey(ctx, "custom", nil); !errors.Is(err, ErrKMSKeyNotFound) {
		t.Fatalf("missing configured default err=%v want ErrKMSKeyNotFound", err)
	}
}
