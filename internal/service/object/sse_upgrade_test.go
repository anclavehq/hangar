package object

import (
	"bytes"
	"context"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/pkg/crypto"
)

func legacyDerivedKey(t *testing.T, algo, keyID string, salt []byte) []byte {
	t.Helper()

	var material []byte
	var info string
	switch algo {
	case SSEAlgoS3:
		if err := sse.Bootstrap(config.MasterKey()); err != nil {
			t.Fatalf("bootstrap keyring: %v", err)
		}
		k, err := sse.KeyBytes(keyID)
		if err != nil {
			t.Fatalf("keyring key %s: %v", keyID, err)
		}
		material, info = k, "hangar-sse-s3"
	case SSEAlgoKMS:
		k, err := sse.KMSKeyMaterial(keyID)
		if err != nil {
			t.Fatalf("kms key %s: %v", keyID, err)
		}
		material, info = k, "hangar-sse-kms"
	}

	key, err := crypto.DeriveKey(material, salt, []byte(info))
	if err != nil {
		t.Fatalf("derive legacy key: %v", err)
	}
	return key
}

func putLegacyDerivedObject(t *testing.T, bucketName, key, algo, keyID string, body []byte) {
	t.Helper()

	salt := randBytes(t, crypto.SaltSize)
	noncePrefix := randBytes(t, crypto.NoncePrefixLen)
	enc := &storage.EncryptParams{Key: legacyDerivedKey(t, algo, keyID, salt), NoncePrefix: noncePrefix, PartNumber: 1}

	ingested, err := storage.IngestObject(bytes.NewReader(body), enc, storage.IngestGuard{})
	if err != nil {
		t.Fatalf("ingest legacy object: %v", err)
	}
	defer storage.UnpinChunks(ingested.ChunkIDs)

	m := &storage.Metadatas{
		Key:            key,
		ETag:           `"legacy"`,
		Size:           ingested.Size,
		ContentType:    "application/octet-stream",
		CreatedAt:      nowMillis(),
		ObjectHash:     ingested.ObjectHash,
		ChunkHashes:    ingested.ChunkIDs,
		ChunkSize:      int64(config.ChunkSize()),
		InlineID:       ingested.InlineID(),
		SSEAlgorithm:   algo,
		SSESalt:        salt,
		SSENoncePrefix: noncePrefix,
		SSEKeyID:       keyID,
	}
	if err := storage.CommitObject(storage.ObjectCommit{Bucket: bucketName, Current: m, Inline: ingested.Inline}); err != nil {
		t.Fatalf("commit legacy object: %v", err)
	}
}

func TestLegacyDerivedObjectsReadableAfterUpgrade(t *testing.T) {
	tests := []struct {
		name  string
		algo  string
		keyID string
		size  int
	}{
		{name: "sse-s3 inline", algo: SSEAlgoS3, keyID: "default", size: 200},
		{name: "sse-s3 multi-chunk", algo: SSEAlgoS3, keyID: "default", size: 1024*4 + 33},
		{name: "sse-kms default key", algo: SSEAlgoKMS, keyID: sse.DefaultKMSKeyID, size: 1024*2 + 1},
		{name: "sse-kms named key", algo: SSEAlgoKMS, keyID: "legacy-app", size: 1024*3 + 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEnvelope(t, localBackendCase(), "bkt")
			if tt.keyID == "legacy-app" {
				createKMSKey(t, tt.keyID)
			}

			body := randBytes(t, tt.size)
			putLegacyDerivedObject(t, "bkt", "old", tt.algo, tt.keyID, body)

			rotateID := tt.keyID
			if tt.algo == SSEAlgoS3 {
				rotateID = sse.DefaultKeyID()
			}
			if _, err := sse.RotateKey(context.Background(), rotateID); err != nil {
				t.Fatalf("rotate %s: %v", rotateID, err)
			}

			if got := readObject(t, "bkt", "old"); !bytes.Equal(got, body) {
				t.Fatal("legacy object unreadable after the upgrade")
			}
			if tt.size > 1024 {
				if got := readRange(t, "bkt", "old", nil, 1000, 100); !bytes.Equal(got, body[1000:1100]) {
					t.Fatal("legacy object range read mismatch")
				}
			}

			if _, err := CopyObject(&CopyObjectRequest{SrcBucket: "bkt", SrcKey: "old", DstBucket: "bkt", DstKey: "new", DstSSE: &SSERequest{Algorithm: tt.algo}}); err != nil {
				t.Fatalf("copy legacy object: %v", err)
			}
			if m := metadataOf(t, "bkt", "new"); len(m.SSESealedKey) == 0 {
				t.Fatal("copy of a legacy object was not re-sealed")
			}
			if got := readObject(t, "bkt", "new"); !bytes.Equal(got, body) {
				t.Fatal("copy of legacy object mismatch")
			}
		})
	}
}

func TestLegacyMultipartUploadCompletesAfterUpgrade(t *testing.T) {
	for _, algo := range []string{SSEAlgoS3, SSEAlgoKMS} {
		t.Run(algo, func(t *testing.T) {
			setupEnvelope(t, localBackendCase(), "bkt")

			keyID := "default"
			if algo == SSEAlgoKMS {
				keyID = sse.DefaultKMSKeyID
			}

			salt := randBytes(t, crypto.SaltSize)
			legacyDerivedKey(t, algo, keyID, salt)

			h := &storage.MultipartHeader{
				UploadID:       "legacy-upload",
				Bucket:         "bkt",
				Key:            "mpu",
				CreatedAt:      nowMillis(),
				SSEAlgorithm:   algo,
				SSESalt:        salt,
				SSENoncePrefix: randBytes(t, crypto.NoncePrefixLen),
				SSEKeyID:       keyID,
			}
			if err := storage.StoreMultipartHeader(h); err != nil {
				t.Fatalf("store legacy header: %v", err)
			}

			part1, part2 := randBytes(t, 1024*2+9), randBytes(t, 300)
			for i, body := range [][]byte{part1, part2} {
				if _, err := UploadPart(&UploadPartRequest{Bucket: "bkt", Key: "mpu", UploadID: h.UploadID, PartNumber: i + 1, Body: bytes.NewReader(body)}); err != nil {
					t.Fatalf("upload part %d: %v", i+1, err)
				}
			}
			if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "bkt", Key: "mpu", UploadID: h.UploadID, Parts: []int{1, 2}}); err != nil {
				t.Fatalf("complete: %v", err)
			}

			m := metadataOf(t, "bkt", "mpu")
			if len(m.SSESealedKey) != 0 {
				t.Fatal("legacy upload gained a sealed key it never had")
			}

			want := append(append([]byte{}, part1...), part2...)
			if got := readObject(t, "bkt", "mpu"); !bytes.Equal(got, want) {
				t.Fatal("legacy multipart upload unreadable after the upgrade")
			}
		})
	}
}
