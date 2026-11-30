package bucket

import (
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestEncryptionPutGetDelete(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateBucket(&CreateBucketRequest{Name: "encb"}); err != nil {
		t.Fatalf("create bucket: %v", err)
	}

	tests := []struct {
		name string
		cfg  *EncryptionConfig
		want *EncryptionConfig
	}{
		{name: "aes256-only", cfg: &EncryptionConfig{Algorithm: "AES256"}},
		{name: "aes256-with-kms-id", cfg: &EncryptionConfig{Algorithm: "AES256", KMSKeyID: "key-1"}},
		{name: "kms-default-key", cfg: &EncryptionConfig{Algorithm: "aws:kms"}},
		{name: "kms-bucket-key", cfg: &EncryptionConfig{Algorithm: "aws:kms", KMSKeyID: "app", BucketKeyEnabled: true}},
		{
			name: "kms-arn-normalized",
			cfg:  &EncryptionConfig{Algorithm: "aws:kms", KMSKeyID: "arn:aws:kms:us-east-1:111122223333:key/app"},
			want: &EncryptionConfig{Algorithm: "aws:kms", KMSKeyID: "app"},
		},
		{
			name: "kms-alias-normalized",
			cfg:  &EncryptionConfig{Algorithm: "aws:kms", KMSKeyID: "alias/app"},
			want: &EncryptionConfig{Algorithm: "aws:kms", KMSKeyID: "app"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := PutEncryption("encb", tt.cfg); err != nil {
				t.Fatalf("put: %v", err)
			}
			got, err := GetEncryption("encb")
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			want := tt.want
			if want == nil {
				want = tt.cfg
			}
			if *got != *want {
				t.Fatalf("got %+v want %+v", got, want)
			}
		})
	}

	if err := DeleteEncryption("encb"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := GetEncryption("encb"); !errors.Is(err, ErrEncryptionNotFound) {
		t.Fatalf("expected ErrEncryptionNotFound, got %v", err)
	}
}

func TestEncryptionRejectsInvalidConfig(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateBucket(&CreateBucketRequest{Name: "encbad"}); err != nil {
		t.Fatalf("create bucket: %v", err)
	}

	tests := []struct {
		name    string
		cfg     *EncryptionConfig
		wantErr error
	}{
		{name: "unsupported algorithm", cfg: &EncryptionConfig{Algorithm: "aws:kms:dsse"}, wantErr: ErrEncryptionAlgorithmInvalid},
		{name: "empty algorithm", cfg: &EncryptionConfig{}, wantErr: ErrEncryptionAlgorithmInvalid},
		{name: "invalid kms key id", cfg: &EncryptionConfig{Algorithm: "aws:kms", KMSKeyID: "bad key"}, wantErr: sse.ErrKMSKeyIDInvalid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := PutEncryption("encbad", tt.cfg); !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v want %v", err, tt.wantErr)
			}
			if _, err := GetEncryption("encbad"); !errors.Is(err, ErrEncryptionNotFound) {
				t.Fatalf("invalid config was stored: %v", err)
			}
		})
	}
}

func TestEncryptionPutOnMissingBucket(t *testing.T) {
	testutil.SetupDB(t)

	err := PutEncryption("nope", &EncryptionConfig{Algorithm: "AES256"})
	if err == nil {
		t.Fatalf("expected error for missing bucket")
	}
}

func TestEncryptionCleanedOnBucketDelete(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateBucket(&CreateBucketRequest{Name: "encdel"}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := PutEncryption("encdel", &EncryptionConfig{Algorithm: "AES256"}); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := DeleteBucket(&DeleteBucketRequest{Name: "encdel"}); err != nil {
		t.Fatalf("delete bucket: %v", err)
	}
	if _, err := GetEncryption("encdel"); !errors.Is(err, ErrEncryptionNotFound) {
		t.Fatalf("expected encryption cleaned, got %v", err)
	}
}
