package object

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
)

func TestSealedDataKeyMovedFailsOnEveryBackend(t *testing.T) {
	for _, bc := range envelopeBackendCases() {
		t.Run(bc.name, func(t *testing.T) {
			setupEnvelope(t, bc, "bkt")
			for _, key := range []string{"src", "dst"} {
				if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: key, Body: bytes.NewReader(randBytes(t, 400)), SSE: &SSERequest{Algorithm: SSEAlgoKMS}}); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}

			src, dst := metadataOf(t, "bkt", "src"), metadataOf(t, "bkt", "dst")
			dst.SSESealedKey = src.SSESealedKey
			if err := storage.StoreMetadataInBucket("bkt", dst); err != nil {
				t.Fatalf("store: %v", err)
			}

			if _, err := GetObject(&GetObjectRequest{Bucket: "bkt", Key: "dst"}); !errors.Is(err, ErrSSEDataKeyMismatch) {
				t.Fatalf("err=%v want ErrSSEDataKeyMismatch", err)
			}
		})
	}
}

func TestDefaultKeyRotationOnVault(t *testing.T) {
	setupEnvelope(t, vaultBackendCase(true), "bkt")

	before := randBytes(t, 900)
	if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "before", Body: bytes.NewReader(before), SSE: &SSERequest{Algorithm: SSEAlgoS3}}); err != nil {
		t.Fatalf("put before: %v", err)
	}
	if _, err := sse.RotateKey(context.Background(), sse.DefaultKeyID()); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	after := randBytes(t, 900)
	if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "after", Body: bytes.NewReader(after), SSE: &SSERequest{Algorithm: SSEAlgoS3}}); err != nil {
		t.Fatalf("put after: %v", err)
	}

	if b, a := metadataOf(t, "bkt", "before").SSEKeyVersion, metadataOf(t, "bkt", "after").SSEKeyVersion; b != 1 || a != 2 {
		t.Fatalf("versions before=%d after=%d", b, a)
	}

	sse.Install(sse.ActiveBackend())
	if got := readObject(t, "bkt", "before"); !bytes.Equal(got, before) {
		t.Fatal("object sealed before rotation is unreadable")
	}
	if got := readObject(t, "bkt", "after"); !bytes.Equal(got, after) {
		t.Fatal("object sealed after rotation is unreadable")
	}
}
