package object

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/sowahq/hangar/internal/service/sse"
	"github.com/sowahq/hangar/internal/storage"
)

func putKMS(t *testing.T, bucketName, key string, body []byte) {
	t.Helper()
	if _, err := PutObject(&PutObjectRequest{Bucket: bucketName, Key: key, Body: bytes.NewReader(body), SSE: &SSERequest{Algorithm: SSEAlgoKMS}}); err != nil {
		t.Fatalf("put %s/%s: %v", bucketName, key, err)
	}
}

func rotateDefault(t *testing.T) {
	t.Helper()
	if _, err := sse.RotateKey(context.Background(), sse.DefaultKeyID()); err != nil {
		t.Fatalf("rotate: %v", err)
	}
}

func versionOf(t *testing.T, bucketName, key string) int64 {
	t.Helper()
	return metadataOf(t, bucketName, key).SSEKeyVersion
}

func startRewrapper(t *testing.T) *Rewrapper {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r, err := StartKMSRewrapper(ctx)
	if err != nil {
		t.Fatalf("start rewrapper: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		r.Wait()
	})
	return r
}

func TestKMSRewrapResealsEveryRecord(t *testing.T) {
	setupEnvelope(t, localBackendCase(), "bkt", "other")
	enableVersioning(t, "vers")

	bodies := map[string][]byte{"a": randBytes(t, 300), "b": randBytes(t, 1024*2+3)}
	for key, body := range bodies {
		putKMS(t, "bkt", key, body)
	}
	putKMS(t, "vers", "doc", randBytes(t, 200))
	latestDoc := randBytes(t, 250)
	putKMS(t, "vers", "doc", latestDoc)
	putKMS(t, "other", "untouched", randBytes(t, 100))
	if _, err := PutObject(&PutObjectRequest{Bucket: "bkt", Key: "plain", Body: bytes.NewReader([]byte("plain"))}); err != nil {
		t.Fatalf("put plain: %v", err)
	}

	rotateDefault(t)

	r := startRewrapper(t)
	if _, err := r.Start(context.Background(), ""); err != nil {
		t.Fatalf("start: %v", err)
	}
	r.Wait()

	status, err := KMSRewrapStatus()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.State != RewrapDone || status.Failed != 0 || status.Rewrapped == 0 {
		t.Fatalf("status=%+v", status)
	}

	for key, body := range bodies {
		if v := versionOf(t, "bkt", key); v != 2 {
			t.Fatalf("%s version=%d want 2", key, v)
		}
		if got := readObject(t, "bkt", key); !bytes.Equal(got, body) {
			t.Fatalf("%s unreadable after rewrap", key)
		}
	}
	if v := versionOf(t, "other", "untouched"); v != 2 {
		t.Fatalf("other bucket version=%d want 2", v)
	}

	versions, err := storage.ListObjectVersions("vers", "doc")
	if err != nil || len(versions) != 2 {
		t.Fatalf("versions=%d err=%v", len(versions), err)
	}
	for _, v := range versions {
		if v.SSEKeyVersion != 2 {
			t.Fatalf("version %s still sealed under v%d", v.VersionID, v.SSEKeyVersion)
		}
		got, err := GetObject(&GetObjectRequest{Bucket: "vers", Key: "doc", VersionID: v.VersionID})
		if err != nil {
			t.Fatalf("get version %s: %v", v.VersionID, err)
		}
		if _, err := readAll(got); err != nil {
			t.Fatalf("read version %s: %v", v.VersionID, err)
		}
	}
	if got := readObject(t, "vers", "doc"); !bytes.Equal(got, latestDoc) {
		t.Fatal("current version mismatch after rewrap")
	}
}

func TestKMSRewrapBucketFilter(t *testing.T) {
	setupEnvelope(t, localBackendCase(), "bkt", "other")
	putKMS(t, "bkt", "in", randBytes(t, 100))
	putKMS(t, "other", "out", randBytes(t, 100))
	rotateDefault(t)

	r := startRewrapper(t)
	if _, err := r.Start(context.Background(), "bkt"); err != nil {
		t.Fatalf("start: %v", err)
	}
	r.Wait()

	if v := versionOf(t, "bkt", "in"); v != 2 {
		t.Fatalf("filtered bucket version=%d want 2", v)
	}
	if v := versionOf(t, "other", "out"); v != 1 {
		t.Fatalf("other bucket version=%d want 1", v)
	}

	if _, err := r.Start(context.Background(), "missing-bucket"); !errors.Is(err, ErrRewrapBucketNotFound) {
		t.Fatalf("unknown bucket err=%v", err)
	}
}

func TestKMSRewrapResumesFromCursor(t *testing.T) {
	setupEnvelope(t, localBackendCase(), "bkt")
	for _, key := range []string{"k1", "k2", "k3"} {
		putKMS(t, "bkt", key, randBytes(t, 100))
	}
	rotateDefault(t)

	interrupted := RewrapStatus{State: RewrapRunning, StartedAt: 1, Cursor: RewrapCursor{Bucket: "bkt", Phase: rewrapPhaseCurrent, AfterKey: "k1"}}
	if err := saveRewrapStatus(interrupted); err != nil {
		t.Fatalf("save: %v", err)
	}

	r := startRewrapper(t)
	r.Wait()

	if v := versionOf(t, "bkt", "k1"); v != 1 {
		t.Fatalf("k1 before the cursor was rewrapped again: version=%d", v)
	}
	for _, key := range []string{"k2", "k3"} {
		if v := versionOf(t, "bkt", key); v != 2 {
			t.Fatalf("%s after the cursor version=%d want 2", key, v)
		}
	}

	status, err := KMSRewrapStatus()
	if err != nil || status.State != RewrapDone || status.StartedAt != 1 {
		t.Fatalf("status=%+v err=%v", status, err)
	}
}

type gatedRewrapBackend struct {
	sse.LocalBackend
	entered chan struct{}
	release chan struct{}
}

func (b gatedRewrapBackend) Rewrap(ctx context.Context, keyID string, sealed, encCtx []byte) (sse.SealedKey, error) {
	b.entered <- struct{}{}
	<-b.release
	return b.LocalBackend.Rewrap(ctx, keyID, sealed, encCtx)
}

func TestKMSRewrapRejectsConcurrentRun(t *testing.T) {
	gated := gatedRewrapBackend{entered: make(chan struct{}, 1), release: make(chan struct{})}
	bc := kmsBackendCase{name: "gated", install: func(t *testing.T) sse.Backend {
		setMaster(t)
		return gated
	}}
	setupEnvelope(t, bc, "bkt")
	putKMS(t, "bkt", "k", randBytes(t, 100))
	rotateDefault(t)

	r := startRewrapper(t)
	if _, err := r.Start(context.Background(), ""); err != nil {
		t.Fatalf("start: %v", err)
	}
	<-gated.entered

	if _, err := r.Start(context.Background(), ""); !errors.Is(err, ErrRewrapRunning) {
		t.Fatalf("second start err=%v want ErrRewrapRunning", err)
	}

	close(gated.release)
	r.Wait()
	if v := versionOf(t, "bkt", "k"); v != 2 {
		t.Fatalf("version=%d want 2", v)
	}
}

func TestKMSRewrapUnsupportedWithoutKeyVersions(t *testing.T) {
	setupEnvelope(t, kesBackendCase(), "bkt")
	putKMS(t, "bkt", "k", randBytes(t, 100))

	r := startRewrapper(t)
	if _, err := r.Start(context.Background(), ""); !errors.Is(err, sse.ErrKMSOperationUnsupported) {
		t.Fatalf("err=%v want ErrKMSOperationUnsupported", err)
	}
}

func readAll(resp *GetObjectResponse) ([]byte, error) {
	var buf bytes.Buffer
	_, err := buf.ReadFrom(resp.Reader)
	return buf.Bytes(), err
}
