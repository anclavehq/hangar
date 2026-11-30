package object

import (
	"bytes"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestUnreadableDefaultEncryptionRefusesWrites(t *testing.T) {
	tests := []struct {
		name  string
		write func() error
	}{
		{
			name: "put",
			write: func() error {
				_, err := PutObject(&PutObjectRequest{Bucket: "enc", Key: "k", Body: bytes.NewReader([]byte("secret")), ContentLength: 6})
				return err
			},
		},
		{
			name: "copy",
			write: func() error {
				_, err := CopyObject(&CopyObjectRequest{SrcBucket: "plain", SrcKey: "src", DstBucket: "enc", DstKey: "k"})
				return err
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupCorruptDefaultEncryption(t)

			if err := tc.write(); err == nil {
				t.Fatal("write succeeded with an unreadable default encryption")
			}
			if _, err := storage.GetMetadataFromBucket("enc", "k"); !errors.Is(err, storage.ErrMetadataNotFound) {
				t.Fatalf("object committed despite the failure: err=%v", err)
			}
		})
	}

	t.Run("initiate multipart", func(t *testing.T) {
		setupCorruptDefaultEncryption(t)

		if _, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "enc", Key: "k"}); err == nil {
			t.Fatal("multipart upload started with an unreadable default encryption")
		}
	})
}

func setupCorruptDefaultEncryption(t *testing.T) {
	t.Helper()
	testutil.SetupServer(t)

	for _, name := range []string{"enc", "plain"} {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	if _, err := PutObject(&PutObjectRequest{Bucket: "plain", Key: "src", Body: bytes.NewReader([]byte("secret")), ContentLength: 6}); err != nil {
		t.Fatalf("seed copy source: %v", err)
	}

	if err := database.LocalStore().Put([]byte("encryption:enc"), []byte("{garbage")); err != nil {
		t.Fatalf("corrupt encryption record: %v", err)
	}
}
