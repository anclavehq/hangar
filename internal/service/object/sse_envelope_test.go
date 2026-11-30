package object

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/service/sse/kes"
	"github.com/anclavehq/hangar/internal/service/sse/kes/kestest"
	"github.com/anclavehq/hangar/internal/service/sse/vault"
	"github.com/anclavehq/hangar/internal/service/sse/vault/vaulttest"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

type kmsBackendCase struct {
	name    string
	install func(t *testing.T) sse.Backend
}

func localBackendCase() kmsBackendCase {
	return kmsBackendCase{name: "local", install: func(t *testing.T) sse.Backend {
		setMaster(t)
		return sse.LocalBackend{}
	}}
}

func installBackend(t *testing.T, b sse.Backend) {
	t.Helper()
	sse.Install(b)
	t.Cleanup(func() { sse.Install(nil) })
}

func setupEnvelope(t *testing.T, bc kmsBackendCase, buckets ...string) {
	t.Helper()
	testutil.SetupServer(t)
	installBackend(t, bc.install(t))

	for _, name := range buckets {
		if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
			t.Fatalf("create bucket %s: %v", name, err)
		}
	}
}

func envelopeRoundTrip(t *testing.T, bc kmsBackendCase, req *SSERequest) {
	t.Helper()
	setupEnvelope(t, bc, "bkt", "dstb")

	small := randBytes(t, 300)
	large := randBytes(t, 1024*3+17)
	for key, body := range map[string][]byte{"small": small, "large": large} {
		if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: key, Body: bytes.NewReader(body), SSE: req}); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		if got := readObject(t, "bkt", key); !bytes.Equal(got, body) {
			t.Fatalf("%s roundtrip mismatch", key)
		}
	}

	m := metadataOf(t, "bkt", "large")
	if len(m.SSESealedKey) == 0 || len(m.SSEKeyCheck) == 0 || len(m.SSESalt) != 0 {
		t.Fatalf("large object is not envelope encrypted: sealed=%d check=%d salt=%d", len(m.SSESealedKey), len(m.SSEKeyCheck), len(m.SSESalt))
	}

	if got := readRange(t, "bkt", "large", nil, 1500, 900); !bytes.Equal(got, large[1500:2400]) {
		t.Fatal("range read mismatch")
	}

	if _, err := CopyObject(&CopyObjectRequest{SrcBucket: "bkt", SrcKey: "large", DstBucket: "dstb", DstKey: "copy", DstSSE: req}); err != nil {
		t.Fatalf("copy: %v", err)
	}
	if got := readObject(t, "dstb", "copy"); !bytes.Equal(got, large) {
		t.Fatal("copy mismatch")
	}
	if dst := metadataOf(t, "dstb", "copy"); bytes.Equal(dst.SSESealedKey, m.SSESealedKey) {
		t.Fatal("copy reused the source sealed data key")
	}

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "bkt", Key: "mpu", SSE: req})
	if err != nil {
		t.Fatalf("initiate: %v", err)
	}
	header, err := storage.GetMultipartHeader("bkt", "mpu", init.UploadID)
	if err != nil || len(header.SSESealedKey) == 0 {
		t.Fatalf("multipart header sealed key missing: err=%v", err)
	}

	part1, part2 := randBytes(t, 1024*2+5), randBytes(t, 700)
	for i, body := range [][]byte{part1, part2} {
		if _, err := UploadPart(&UploadPartRequest{Bucket: "bkt", Key: "mpu", UploadID: init.UploadID, PartNumber: i + 1, Body: bytes.NewReader(body)}); err != nil {
			t.Fatalf("upload part %d: %v", i+1, err)
		}
	}
	if _, err := UploadPartCopy(&UploadPartCopyRequest{
		DstBucket: "bkt", DstKey: "mpu", UploadID: init.UploadID, PartNumber: 3,
		SrcBucket: "bkt", SrcKey: "large", HasRange: true, RangeStart: 100, RangeEnd: 1199,
	}); err != nil {
		t.Fatalf("upload part copy: %v", err)
	}
	if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "bkt", Key: "mpu", UploadID: init.UploadID, Parts: []int{1, 2, 3}}); err != nil {
		t.Fatalf("complete: %v", err)
	}

	want := append(append(append([]byte{}, part1...), part2...), large[100:1200]...)
	if got := readObject(t, "bkt", "mpu"); !bytes.Equal(got, want) {
		t.Fatalf("multipart mismatch: got %d want %d", len(got), len(want))
	}
	if got := readRange(t, "bkt", "mpu", nil, 2000, 1000); !bytes.Equal(got, want[2000:3000]) {
		t.Fatal("multipart range mismatch")
	}
}

func vaultBackendCase(derived bool) kmsBackendCase {
	name := "vault"
	if derived {
		name = "vault-derived"
	}
	return kmsBackendCase{name: name, install: func(t *testing.T) sse.Backend {
		srv := vaulttest.NewServer(t)
		srv.AddKey("hangar-default", derived)
		b, err := vault.New(vault.Config{Endpoint: srv.URL, Mount: vaulttest.Mount, DefaultKey: "hangar-default", Auth: vault.StaticToken(vaulttest.RootToken), HTTPClient: srv.Client()})
		if err != nil {
			t.Fatalf("vault backend: %v", err)
		}
		return b
	}}
}

func kesBackendCase() kmsBackendCase {
	return kmsBackendCase{name: "kes", install: func(t *testing.T) sse.Backend {
		srv := kestest.NewServer(t)
		b, err := kes.New(kes.Config{Endpoint: srv.URL, DefaultKey: "hangar-default", HTTPClient: &http.Client{Transport: &http.Transport{TLSClientConfig: srv.ClientTLS(t)}}})
		if err != nil {
			t.Fatalf("kes backend: %v", err)
		}
		return b
	}}
}

func envelopeBackendCases() []kmsBackendCase {
	return []kmsBackendCase{localBackendCase(), vaultBackendCase(false), vaultBackendCase(true), kesBackendCase()}
}

func TestEnvelopeRoundTrip(t *testing.T) {
	for _, bc := range envelopeBackendCases() {
		for _, req := range []*SSERequest{
			{Algorithm: SSEAlgoS3},
			{Algorithm: SSEAlgoKMS},
			{Algorithm: SSEAlgoKMS, Context: "eyJ0ZWFtIjoiYSJ9"},
		} {
			t.Run(bc.name+"/"+req.Algorithm+"/"+req.Context, func(t *testing.T) {
				envelopeRoundTrip(t, bc, req)
			})
		}
	}
}

func TestSealedDataKeyBoundToObject(t *testing.T) {
	tests := []struct {
		name   string
		tamper func(t *testing.T, src, dst *storage.Metadatas)
	}{
		{name: "moved to another key", tamper: func(t *testing.T, src, dst *storage.Metadatas) {
			dst.SSESealedKey, dst.SSEKeyCheck = src.SSESealedKey, src.SSEKeyCheck
		}},
		{name: "moved to another kms key id", tamper: func(t *testing.T, src, dst *storage.Metadatas) {
			createKMSKey(t, "other")
			dst.SSEKeyID = "other"
		}},
		{name: "context changed", tamper: func(t *testing.T, src, dst *storage.Metadatas) {
			dst.SSEContext = "eyJ0ZWFtIjoiYiJ9"
		}},
		{name: "key check replaced", tamper: func(t *testing.T, src, dst *storage.Metadatas) {
			dst.SSEKeyCheck = src.SSEKeyCheck
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupEnvelope(t, localBackendCase(), "bkt")
			put := &SSERequest{Algorithm: SSEAlgoKMS, Context: "eyJ0ZWFtIjoiYSJ9"}
			for _, key := range []string{"src", "dst"} {
				if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: key, Body: bytes.NewReader(randBytes(t, 500)), SSE: put}); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}

			src, dst := metadataOf(t, "bkt", "src"), metadataOf(t, "bkt", "dst")
			tt.tamper(t, src, dst)
			if err := storage.StoreMetadataInBucket("bkt", dst); err != nil {
				t.Fatalf("store tampered metadata: %v", err)
			}

			logged := captureLog(t)
			if _, err := GetObject(&GetObjectRequest{Bucket: "bkt", Key: "dst"}); !errors.Is(err, ErrSSEDataKeyMismatch) {
				t.Fatalf("err=%v want ErrSSEDataKeyMismatch", err)
			}

			line := logged.String()
			for _, want := range []string{"object tampered", `"bucket":"bkt"`, `"key":"dst"`, `"version_id":"` + dst.VersionID + `"`, `"kms_key_id":"` + dst.SSEKeyID + `"`} {
				if !strings.Contains(line, want) {
					t.Fatalf("log %q lacks %s", line, want)
				}
			}
			for _, secret := range [][]byte{dst.SSESealedKey, dst.SSEKeyCheck} {
				if strings.Contains(line, base64.StdEncoding.EncodeToString(secret)) || strings.Contains(line, hex.EncodeToString(secret)) {
					t.Fatalf("log %q carries key material", line)
				}
			}
		})
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLog(t *testing.T) *lockedBuffer {
	t.Helper()
	out := &lockedBuffer{}
	previous := log.DefaultLogger.Writer
	log.DefaultLogger.Writer = &log.IOWriter{Writer: out}
	t.Cleanup(func() { log.DefaultLogger.Writer = previous })
	return out
}

type contextBlindBackend struct {
	sse.LocalBackend
}

func (b contextBlindBackend) GenerateDataKey(ctx context.Context, keyID string, _ []byte) (sse.DataKey, error) {
	return b.LocalBackend.GenerateDataKey(ctx, keyID, nil)
}

func (b contextBlindBackend) Decrypt(ctx context.Context, keyID string, sealed, _ []byte) ([]byte, error) {
	return b.LocalBackend.Decrypt(ctx, keyID, sealed, nil)
}

func TestKeyCheckBindsWhenBackendIgnoresContext(t *testing.T) {
	blind := kmsBackendCase{name: "blind", install: func(t *testing.T) sse.Backend {
		setMaster(t)
		return contextBlindBackend{}
	}}
	setupEnvelope(t, blind, "bkt")

	for _, key := range []string{"src", "dst"} {
		if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: key, Body: bytes.NewReader(randBytes(t, 500)), SSE: &SSERequest{Algorithm: SSEAlgoS3}}); err != nil {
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
}

type unavailableBackend struct {
	sse.LocalBackend
}

func (unavailableBackend) GenerateDataKey(context.Context, string, []byte) (sse.DataKey, error) {
	return sse.DataKey{}, sse.ErrKMSUnavailable
}

func (unavailableBackend) Decrypt(context.Context, string, []byte, []byte) ([]byte, error) {
	return nil, sse.ErrKMSUnavailable
}

func chunkFileCount(t *testing.T) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(config.ChunksPath(), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk chunks: %v", err)
	}
	return count
}

func TestKMSUnavailableFailsClosed(t *testing.T) {
	for _, req := range []*SSERequest{{Algorithm: SSEAlgoS3}, {Algorithm: SSEAlgoKMS}} {
		t.Run(req.Algorithm, func(t *testing.T) {
			setupEnvelope(t, localBackendCase(), "bkt")

			body := randBytes(t, 1024*2)
			if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "up", Body: bytes.NewReader(body), SSE: req}); err != nil {
				t.Fatalf("seed put: %v", err)
			}
			chunksBefore := chunkFileCount(t)

			installBackend(t, unavailableBackend{})

			if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "down", Body: bytes.NewReader(body), SSE: req}); !errors.Is(err, ErrSSEKMSUnavailable) {
				t.Fatalf("put err=%v want ErrSSEKMSUnavailable", err)
			}
			if _, err := GetMetadata("bkt", "down"); err == nil {
				t.Fatal("metadata written while the KMS was down")
			}
			if after := chunkFileCount(t); after != chunksBefore {
				t.Fatalf("chunks written while the KMS was down: %d -> %d", chunksBefore, after)
			}

			if _, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "bkt", Key: "mpu", SSE: req}); !errors.Is(err, ErrSSEKMSUnavailable) {
				t.Fatalf("initiate err=%v want ErrSSEKMSUnavailable", err)
			}
			if _, err := GetObject(&GetObjectRequest{Bucket: "bkt", Key: "up"}); !errors.Is(err, ErrSSEKMSUnavailable) {
				t.Fatalf("get err=%v want ErrSSEKMSUnavailable", err)
			}
		})
	}
}

func TestKMSRotationKeepsOldObjectsReadable(t *testing.T) {
	for _, req := range []*SSERequest{{Algorithm: SSEAlgoS3}, {Algorithm: SSEAlgoKMS, KMSKeyID: "app"}} {
		t.Run(req.Algorithm, func(t *testing.T) {
			setupEnvelope(t, localBackendCase(), "bkt")
			createKMSKey(t, "app")

			before := randBytes(t, 1024+3)
			if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "before", Body: bytes.NewReader(before), SSE: req}); err != nil {
				t.Fatalf("put before: %v", err)
			}

			keyID := req.KMSKeyID
			if keyID == "" {
				keyID = sse.DefaultKeyID()
			}
			if _, err := sse.RotateKey(context.Background(), keyID); err != nil {
				t.Fatalf("rotate: %v", err)
			}
			sse.Install(sse.LocalBackend{})

			after := randBytes(t, 800)
			if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "after", Body: bytes.NewReader(after), SSE: req}); err != nil {
				t.Fatalf("put after: %v", err)
			}

			if v := metadataOf(t, "bkt", "before").SSEKeyVersion; v != 1 {
				t.Fatalf("old object version=%d want 1", v)
			}
			if v := metadataOf(t, "bkt", "after").SSEKeyVersion; v != 2 {
				t.Fatalf("new object version=%d want 2", v)
			}
			if got := readObject(t, "bkt", "before"); !bytes.Equal(got, before) {
				t.Fatal("object sealed before rotation is unreadable")
			}
			if got := readObject(t, "bkt", "after"); !bytes.Equal(got, after) {
				t.Fatal("object sealed after rotation is unreadable")
			}
		})
	}
}

type countingBackend struct {
	sse.LocalBackend
	decrypts *atomic.Int64
}

func (b countingBackend) Decrypt(ctx context.Context, keyID string, sealed, encCtx []byte) ([]byte, error) {
	b.decrypts.Add(1)
	return b.LocalBackend.Decrypt(ctx, keyID, sealed, encCtx)
}

func TestDataKeyCacheAvoidsBackendCalls(t *testing.T) {
	decrypts := &atomic.Int64{}
	counting := kmsBackendCase{name: "counting", install: func(t *testing.T) sse.Backend {
		setMaster(t)
		return countingBackend{decrypts: decrypts}
	}}
	setupEnvelope(t, counting, "bkt")

	body := randBytes(t, 1024*2+1)
	if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "hot", Body: bytes.NewReader(body), SSE: &SSERequest{Algorithm: SSEAlgoKMS}}); err != nil {
		t.Fatalf("put: %v", err)
	}

	readObject(t, "bkt", "hot")
	if n := decrypts.Load(); n != 0 {
		t.Fatalf("read after write hit the backend %d times", n)
	}

	sse.Install(countingBackend{decrypts: decrypts})
	for range 3 {
		if got := readObject(t, "bkt", "hot"); !bytes.Equal(got, body) {
			t.Fatal("cached read mismatch")
		}
	}
	if n := decrypts.Load(); n != 1 {
		t.Fatalf("three reads with a cold cache hit the backend %d times, want 1", n)
	}
}
