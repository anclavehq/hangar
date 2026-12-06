package object

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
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

type faultyRewrapBackend struct {
	sse.LocalBackend

	mu    sync.Mutex
	calls int
	fail  func(call int, ctx context.Context) error
}

func (b *faultyRewrapBackend) Rewrap(ctx context.Context, keyID string, sealed, encCtx []byte) (sse.SealedKey, error) {
	b.mu.Lock()
	b.calls++
	call, fail := b.calls, b.fail
	b.mu.Unlock()

	if fail != nil {
		if err := fail(call, ctx); err != nil {
			return sse.SealedKey{}, err
		}
	}
	return b.LocalBackend.Rewrap(ctx, keyID, sealed, encCtx)
}

func (b *faultyRewrapBackend) heal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = nil
}

func setupFaultyRewrap(t *testing.T, fail func(call int, ctx context.Context) error, keys ...string) *faultyRewrapBackend {
	t.Helper()

	backend := &faultyRewrapBackend{fail: fail}
	setupEnvelope(t, kmsBackendCase{name: "faulty", install: func(t *testing.T) sse.Backend {
		setMaster(t)
		return backend
	}}, "bkt")
	for _, key := range keys {
		putKMS(t, "bkt", key, randBytes(t, 100))
	}
	rotateDefault(t)
	return backend
}

func runRewrapToEnd(t *testing.T, r *Rewrapper) RewrapStatus {
	t.Helper()

	if _, err := r.Start(context.Background(), "bkt"); err != nil {
		t.Fatalf("start: %v", err)
	}
	r.Wait()

	status, err := KMSRewrapStatus()
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	return status
}

func TestKMSRewrapStopsAtAnUnreachableBackendAndResumes(t *testing.T) {
	keys := []string{"k1", "k2", "k3", "k4"}
	backend := setupFaultyRewrap(t, func(call int, _ context.Context) error {
		if call == 2 {
			return sse.ErrKMSUnavailable
		}
		return nil
	}, keys...)

	r := startRewrapper(t)
	status := runRewrapToEnd(t, r)
	if status.State != RewrapFailed || status.Cursor.AfterKey != "k1" || status.LastError == "" {
		t.Fatalf("status=%+v want failed with the cursor after k1", status)
	}
	for _, key := range []string{"k2", "k3", "k4"} {
		if v := versionOf(t, "bkt", key); v != 1 {
			t.Fatalf("%s version=%d want 1: the job went past the unreachable backend", key, v)
		}
	}

	backend.heal()
	status = runRewrapToEnd(t, r)
	if status.State != RewrapDone || status.Failed != 0 {
		t.Fatalf("resumed status=%+v want done without failures", status)
	}
	for _, key := range keys {
		if v := versionOf(t, "bkt", key); v != 2 {
			t.Fatalf("%s version=%d want 2 after resume", key, v)
		}
	}
}

func TestKMSRewrapCancelKeepsTheCursorBeforeUnfinishedRecords(t *testing.T) {
	entered := make(chan struct{}, 1)
	backend := setupFaultyRewrap(t, func(call int, ctx context.Context) error {
		if call != 1 {
			return nil
		}
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}, "k1", "k2", "k3")

	ctx, cancel := context.WithCancel(context.Background())
	first, err := StartKMSRewrapper(ctx)
	if err != nil {
		t.Fatalf("start rewrapper: %v", err)
	}
	if _, err := first.Start(context.Background(), "bkt"); err != nil {
		t.Fatalf("start: %v", err)
	}
	<-entered
	cancel()
	first.Wait()

	status, err := KMSRewrapStatus()
	if err != nil || status.State != RewrapRunning || status.Cursor.AfterKey != "" {
		t.Fatalf("status=%+v err=%v want running with the cursor before k1", status, err)
	}

	backend.heal()
	startRewrapper(t).Wait()

	for _, key := range []string{"k1", "k2", "k3"} {
		if v := versionOf(t, "bkt", key); v != 2 {
			t.Fatalf("%s version=%d want 2 after the restart", key, v)
		}
	}
}

func TestKMSRewrapWithFailedRecordsEndsFailed(t *testing.T) {
	backend := setupFaultyRewrap(t, func(call int, _ context.Context) error {
		if call == 2 {
			return sse.ErrKMSDecryptFailed
		}
		return nil
	}, "k1", "k2", "k3")

	r := startRewrapper(t)
	status := runRewrapToEnd(t, r)
	if status.State != RewrapFailed || status.Failed != 1 || status.Rewrapped != 2 || status.LastError == "" {
		t.Fatalf("status=%+v want failed with one failed record", status)
	}

	backend.heal()
	status = runRewrapToEnd(t, r)
	if status.State != RewrapDone || status.Failed != 0 {
		t.Fatalf("rerun status=%+v want done without failures", status)
	}
	if v := versionOf(t, "bkt", "k2"); v != 2 {
		t.Fatalf("k2 version=%d want 2 after the rerun", v)
	}
}

func TestKMSRewrapCountsEachVersionOnce(t *testing.T) {
	const versions = 4

	tests := []struct {
		name     string
		failCall int
	}{
		{name: "uninterrupted"},
		{name: "backend unreachable on the current object", failCall: 1},
		{name: "backend unreachable at the first noncurrent version", failCall: 2},
		{name: "backend unreachable in the middle of the version pass", failCall: 3},
		{name: "backend unreachable at the last version", failCall: 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &faultyRewrapBackend{}
			if tt.failCall > 0 {
				backend.fail = func(call int, _ context.Context) error {
					if call == tt.failCall {
						return sse.ErrKMSUnavailable
					}
					return nil
				}
			}
			setupEnvelope(t, kmsBackendCase{name: "faulty", install: func(t *testing.T) sse.Backend {
				setMaster(t)
				return backend
			}})
			enableVersioning(t, "bkt")
			for range versions {
				putKMS(t, "bkt", "doc", randBytes(t, 100))
			}
			rotateDefault(t)

			r := startRewrapper(t)
			status := runRewrapToEnd(t, r)
			if tt.failCall > 0 {
				if status.State != RewrapFailed {
					t.Fatalf("status=%+v want failed at the unreachable backend", status)
				}
				backend.heal()
				status = runRewrapToEnd(t, r)
			}

			if status.State != RewrapDone || status.Failed != 0 {
				t.Fatalf("status=%+v want done without failures", status)
			}
			if status.Scanned != versions || status.Rewrapped != versions {
				t.Fatalf("scanned=%d rewrapped=%d want %d each", status.Scanned, status.Rewrapped, versions)
			}

			wantCalls := versions
			if tt.failCall > 0 {
				wantCalls++
			}
			if backend.calls != wantCalls {
				t.Fatalf("kms rewrap calls=%d want %d", backend.calls, wantCalls)
			}
		})
	}
}

func setRewrapCluster(t *testing.T, self string, alive ...string) {
	t.Helper()
	SetRewrapCluster(self, func(node string) bool { return slices.Contains(alive, node) })
	t.Cleanup(func() { rewrapNodes.Store(nil) })
}

func TestKMSRewrapResumesOnlyOnTheNodeThatStartedIt(t *testing.T) {
	setupEnvelope(t, localBackendCase(), "bkt")
	putKMS(t, "bkt", "k1", randBytes(t, 100))
	rotateDefault(t)
	setRewrapCluster(t, "b", "a")

	if err := saveRewrapStatus(RewrapStatus{State: RewrapRunning, Node: "a", StartedAt: 1}); err != nil {
		t.Fatalf("save: %v", err)
	}
	r := startRewrapper(t)
	r.Wait()
	if v := versionOf(t, "bkt", "k1"); v != 1 {
		t.Fatalf("node b resumed the job node a runs: version=%d", v)
	}

	if _, err := r.Start(context.Background(), ""); !errors.Is(err, ErrRewrapRunning) {
		t.Fatalf("start while node a runs the job: err=%v, want ErrRewrapRunning", err)
	}
}

func TestKMSRewrapIsTakenOverFromADownNode(t *testing.T) {
	setupEnvelope(t, localBackendCase(), "bkt")
	for _, key := range []string{"k1", "k2"} {
		putKMS(t, "bkt", key, randBytes(t, 100))
	}
	rotateDefault(t)
	setRewrapCluster(t, "b")

	interrupted := RewrapStatus{State: RewrapRunning, Node: "a", StartedAt: 1, Cursor: RewrapCursor{Bucket: "bkt", Phase: rewrapPhaseCurrent, AfterKey: "k1"}}
	if err := saveRewrapStatus(interrupted); err != nil {
		t.Fatalf("save: %v", err)
	}
	r := startRewrapper(t)
	if _, err := r.Start(context.Background(), ""); err != nil {
		t.Fatalf("take over from a down node: %v", err)
	}
	r.Wait()

	if v := versionOf(t, "bkt", "k1"); v != 1 {
		t.Fatalf("k1 before the cursor was rewrapped again: version=%d", v)
	}
	if v := versionOf(t, "bkt", "k2"); v != 2 {
		t.Fatalf("k2 version=%d want 2", v)
	}
	status, err := KMSRewrapStatus()
	if err != nil || status.State != RewrapDone || status.Node != "b" {
		t.Fatalf("status=%+v err=%v", status, err)
	}
}

func TestKMSRewrapStopsOnceAnotherNodeTookItOver(t *testing.T) {
	setupEnvelope(t, localBackendCase(), "bkt")
	setRewrapCluster(t, "a")
	if err := saveRewrapStatus(RewrapStatus{State: RewrapRunning, Node: "b"}); err != nil {
		t.Fatalf("save: %v", err)
	}

	job := &rewrapJob{status: RewrapStatus{State: RewrapRunning, Node: "a"}}
	if err := job.save(); !errors.Is(err, errRewrapTakenOver) {
		t.Fatalf("save after a takeover: err=%v, want errRewrapTakenOver", err)
	}
	if status, _ := KMSRewrapStatus(); status.Node != "b" {
		t.Fatalf("the stale job overwrote the state: %+v", status)
	}
}
