package object

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/sowahq/hangar/internal/testutil"
	"github.com/zeebo/blake3"
)

func blake3Hex(data []byte) string {
	sum := blake3.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestPutObjectHashIsBlake3OfContent(t *testing.T) {
	custKey := []byte(strings.Repeat("k", 32))

	tests := []struct {
		name     string
		compress bool
		master   bool
		sse      *SSERequest
		size     int
	}{
		{name: "plain single chunk", size: 512},
		{name: "plain multi chunk", size: 1024*3 + 17},
		{name: "compressed single chunk", compress: true, size: 512},
		{name: "compressed multi chunk", compress: true, size: 1024*3 + 17},
		{name: "sse-s3 multi chunk", master: true, sse: &SSERequest{Algorithm: SSEAlgoS3}, size: 1024*3 + 17},
		{name: "sse-c multi chunk", sse: customerSSE(t, custKey), size: 1024*3 + 17},
		{name: "sse-c compressed multi chunk", compress: true, sse: customerSSE(t, custKey), size: 1024*3 + 17},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			config.SetCompressionForTest(tc.compress)
			t.Cleanup(func() { config.SetCompressionForTest(false) })
			if tc.master {
				setMaster(t)
			}

			body := bytes.Repeat([]byte("hangar object hash "), tc.size/19+1)[:tc.size]
			resp, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj", Body: bytes.NewReader(body), SSE: tc.sse})
			if err != nil {
				t.Fatalf("PutObject: %v", err)
			}

			if want := blake3Hex(body); resp.ObjectHash != want {
				t.Fatalf("object_hash=%s want blake3(content)=%s", resp.ObjectHash, want)
			}
		})
	}
}

func TestMultipartObjectHashIsCombinedETag(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "mphash")

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "mphash", Key: "obj"})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}

	parts := [][]byte{bytes.Repeat([]byte("A"), 2048), bytes.Repeat([]byte("B"), 700)}
	for i, p := range parts {
		if _, err := UploadPart(&UploadPartRequest{Bucket: "mphash", Key: "obj", UploadID: init.UploadID, PartNumber: i + 1, Body: bytes.NewReader(p)}); err != nil {
			t.Fatalf("UploadPart %d: %v", i+1, err)
		}
	}

	res, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "mphash", Key: "obj", UploadID: init.UploadID, Parts: []int{1, 2}})
	if err != nil {
		t.Fatalf("CompleteMultipart: %v", err)
	}

	if want := strings.Trim(res.ETag, `"`); res.ObjectHash != want {
		t.Fatalf("object_hash=%s want combined etag %s", res.ObjectHash, want)
	}
}

func hashTestBody(size int) []byte {
	return bytes.Repeat([]byte("deferred object hash "), size/21+1)[:size]
}

func listedObjectHash(t *testing.T, bucketName, key string) string {
	t.Helper()

	res, err := ListObjectsInBucket(context.Background(), ListObjectsRequest{Bucket: bucketName})
	if err != nil {
		t.Fatalf("ListObjectsInBucket: %v", err)
	}
	for _, o := range res.Objects {
		if o.Key == key {
			return o.ObjectHash
		}
	}
	t.Fatalf("object %s not listed", key)
	return ""
}

func TestDeferredObjectHashMatchesInlineHash(t *testing.T) {
	tests := []struct {
		name     string
		compress bool
		size     int
	}{
		{name: "inline", size: 4096},
		{name: "inline compressed", compress: true, size: 4096},
		{name: "chunked", size: storage.InlineMaxBytes + 4096},
		{name: "chunked compressed", compress: true, size: storage.InlineMaxBytes + 4096},
		{name: "empty", size: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			config.SetCompressionForTest(tc.compress)
			t.Cleanup(func() { config.SetCompressionForTest(false) })

			body := hashTestBody(tc.size)

			eager, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "eager", Body: bytes.NewReader(body)})
			if err != nil {
				t.Fatalf("PutObject eager: %v", err)
			}
			if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "deferred", Body: bytes.NewReader(body), DeferObjectHash: true}); err != nil {
				t.Fatalf("PutObject deferred: %v", err)
			}

			if got := metadataOf(t, "b", "deferred").ObjectHash; got != "" {
				t.Fatalf("deferred object_hash stored eagerly: %s", got)
			}

			want := blake3Hex(body)
			if eager.ObjectHash != want {
				t.Fatalf("eager object_hash=%s want %s", eager.ObjectHash, want)
			}

			for _, key := range []string{"eager", "deferred"} {
				if got := listedObjectHash(t, "b", key); got != want {
					t.Fatalf("listed %s object_hash=%s want %s", key, got, want)
				}
			}

			if got := metadataOf(t, "b", "deferred").ObjectHash; got != want {
				t.Fatalf("listed object_hash not persisted: %q want %s", got, want)
			}
		})
	}
}

func TestDeferredObjectHashStaysInlineForEncryptedObjects(t *testing.T) {
	custKey := []byte(strings.Repeat("k", 32))

	tests := []struct {
		name   string
		master bool
		sse    *SSERequest
	}{
		{name: "sse-s3", master: true, sse: &SSERequest{Algorithm: SSEAlgoS3}},
		{name: "sse-c", sse: customerSSE(t, custKey)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if tc.master {
				setMaster(t)
			}

			body := hashTestBody(2048)
			resp, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "obj", Body: bytes.NewReader(body), SSE: tc.sse, DeferObjectHash: true})
			if err != nil {
				t.Fatalf("PutObject: %v", err)
			}

			want := blake3Hex(body)
			if resp.ObjectHash != want {
				t.Fatalf("response object_hash=%s want %s", resp.ObjectHash, want)
			}
			if got := metadataOf(t, "b", "obj").ObjectHash; got != want {
				t.Fatalf("stored object_hash=%s want %s", got, want)
			}
		})
	}
}

func TestBackfillObjectHash(t *testing.T) {
	tests := []struct {
		name       string
		versioned  bool
		overwrite  bool
		deleteLast bool
	}{
		{name: "unversioned"},
		{name: "versioned", versioned: true},
		{name: "overwritten before backfill", overwrite: true},
		{name: "deleted before backfill", deleteLast: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			if tc.versioned {
				enableVersioning(t, "hashes")
			} else {
				setupMpuBucket(t, "hashes")
			}

			body := hashTestBody(3000)
			resp, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: "obj", Body: bytes.NewReader(body), DeferObjectHash: true})
			if err != nil {
				t.Fatalf("PutObject: %v", err)
			}
			target := objectHashTarget{bucket: "hashes", key: "obj", versionID: resp.VersionID}

			var replacement []byte
			if tc.overwrite {
				replacement = hashTestBody(1500)
				if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: "obj", Body: bytes.NewReader(replacement), DeferObjectHash: true}); err != nil {
					t.Fatalf("PutObject overwrite: %v", err)
				}
			}
			if tc.deleteLast {
				if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "hashes", Key: "obj"}); err != nil {
					t.Fatalf("DeleteObject: %v", err)
				}
			}

			if err := hashBackfill.backfill(context.Background(), target); err != nil {
				t.Fatalf("backfillObjectHash: %v", err)
			}

			if tc.deleteLast {
				if _, err := storage.GetMetadataFromBucket("hashes", "obj"); err == nil {
					t.Fatal("backfill resurrected a deleted object")
				}
				return
			}

			current := metadataOf(t, "hashes", "obj")
			if tc.overwrite {
				if current.ObjectHash != blake3Hex(replacement) {
					t.Fatalf("replacement object_hash=%q want %s", current.ObjectHash, blake3Hex(replacement))
				}
				return
			}

			if current.ObjectHash != blake3Hex(body) {
				t.Fatalf("current object_hash=%q want %s", current.ObjectHash, blake3Hex(body))
			}
			if tc.versioned {
				v, err := storage.GetObjectVersion("hashes", "obj", resp.VersionID)
				if err != nil {
					t.Fatalf("GetObjectVersion: %v", err)
				}
				if v.ObjectHash != blake3Hex(body) {
					t.Fatalf("version object_hash=%q want %s", v.ObjectHash, blake3Hex(body))
				}
			}
		})
	}
}

func TestCopyOfDeferredObjectListsSourceHash(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "hashes")

	body := hashTestBody(storage.InlineMaxBytes + 10)
	if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: "src", Body: bytes.NewReader(body), DeferObjectHash: true}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if _, err := CopyObject(&CopyObjectRequest{SrcBucket: "hashes", SrcKey: "src", DstBucket: "hashes", DstKey: "dst"}); err != nil {
		t.Fatalf("CopyObject: %v", err)
	}

	want := blake3Hex(body)
	for _, key := range []string{"src", "dst"} {
		if got := listedObjectHash(t, "hashes", key); got != want {
			t.Fatalf("listed %s object_hash=%s want %s", key, got, want)
		}
	}
}

func TestStoreObjectHashIgnoresReplacedObject(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "hashes")

	original := hashTestBody(3000)
	if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: "obj", Body: bytes.NewReader(original), DeferObjectHash: true}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	snapshot := metadataOf(t, "hashes", "obj")

	if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: "obj", Body: bytes.NewReader(hashTestBody(1500)), DeferObjectHash: true}); err != nil {
		t.Fatalf("PutObject overwrite: %v", err)
	}

	if err := storeObjectHash("hashes", snapshot, blake3Hex(original)); err != nil {
		t.Fatalf("storeObjectHash: %v", err)
	}

	if got := metadataOf(t, "hashes", "obj").ObjectHash; got != "" {
		t.Fatalf("stale hash stored on the replacement: %s", got)
	}
}

func TestListPendingObjectHashes(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "hashes")

	put := func(key string, deferHash bool) {
		t.Helper()
		if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: key, Body: bytes.NewReader(hashTestBody(100)), DeferObjectHash: deferHash}); err != nil {
			t.Fatalf("PutObject %s: %v", key, err)
		}
	}
	put("a-pending", true)
	put("b-hashed", false)
	put("c-pending", true)
	put("d-pending", true)

	tests := []struct {
		name  string
		limit int
		want  [][]string
	}{
		{name: "single batch", limit: 10, want: [][]string{{"a-pending", "c-pending", "d-pending"}}},
		{name: "paged", limit: 2, want: [][]string{{"a-pending", "c-pending"}, {"d-pending"}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var cursor []byte
			for i, wantPage := range append(tc.want, nil) {
				page, err := storage.ListPendingObjectHashes(cursor, tc.limit)
				if err != nil {
					t.Fatalf("ListPendingObjectHashes page %d: %v", i, err)
				}

				var keys []string
				for _, p := range page {
					if p.Bucket != "hashes" {
						t.Fatalf("bucket=%q want hashes", p.Bucket)
					}
					keys = append(keys, p.Key)
				}
				if strings.Join(keys, ",") != strings.Join(wantPage, ",") {
					t.Fatalf("page %d keys=%v want %v", i, keys, wantPage)
				}
				if len(page) > 0 {
					cursor = page[len(page)-1].Cursor()
				}
			}
		})
	}
}

func TestBackfillScanHashesDroppedObjects(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "hashes")

	bodies := map[string][]byte{"one": hashTestBody(200), "two": hashTestBody(storage.InlineMaxBytes + 300)}
	for key, body := range bodies {
		if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: key, Body: bytes.NewReader(body), DeferObjectHash: true}); err != nil {
			t.Fatalf("PutObject %s: %v", key, err)
		}
	}

	backfill := newObjectHashBackfill(1)
	backfill.scanPending(context.Background())

	for key, body := range bodies {
		if got := metadataOf(t, "hashes", key).ObjectHash; got != blake3Hex(body) {
			t.Fatalf("%s object_hash=%q want %s", key, got, blake3Hex(body))
		}
	}
}

func TestEnqueueFlagsScanWhenDropped(t *testing.T) {
	tests := []struct {
		name         string
		running      bool
		capacity     int
		overflowFull bool
		wantScan     bool
		wantOverflow int
	}{
		{name: "worker stopped", running: false, capacity: 1, wantScan: true},
		{name: "queue full parks the target", running: true, capacity: 0, wantScan: false, wantOverflow: 1},
		{name: "queue and overflow full", running: true, capacity: 0, overflowFull: true, wantScan: true, wantOverflow: objectHashOverflowCap},
		{name: "queued", running: true, capacity: 1, wantScan: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			backfill := newObjectHashBackfill(tc.capacity)
			backfill.running.Store(tc.running)
			if tc.overflowFull {
				for i := 0; i < objectHashOverflowCap; i++ {
					backfill.addOverflow(objectHashTarget{bucket: "hashes", key: fmt.Sprint(i)})
				}
			}

			backfill.enqueue("hashes", &storage.Metadatas{Key: "obj"})

			if got := backfill.needsScan.Load(); got != tc.wantScan {
				t.Fatalf("needsScan=%v want %v", got, tc.wantScan)
			}
			if got := len(backfill.overflow); got != tc.wantOverflow {
				t.Fatalf("overflow=%d want %d", got, tc.wantOverflow)
			}
		})
	}
}

func TestOverflowedTargetsAreHashedWithoutFullScan(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "hashes")

	body := hashTestBody(500)
	if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: "parked", Body: bytes.NewReader(body), DeferObjectHash: true}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}

	backfill := newObjectHashBackfill(0)
	backfill.running.Store(true)
	backfill.enqueue("hashes", metadataOf(t, "hashes", "parked"))
	backfill.catchUp(context.Background(), time.Now())

	if got := metadataOf(t, "hashes", "parked").ObjectHash; got != blake3Hex(body) {
		t.Fatalf("object_hash=%q want %s", got, blake3Hex(body))
	}
	if backfill.needsScan.Load() {
		t.Fatal("parked target fell back to a full scan")
	}
}

func TestFailedBackfillIsRetriedBounded(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "hashes")

	body := hashTestBody(storage.InlineMaxBytes + 4096)
	if _, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: "broken", Body: bytes.NewReader(body), DeferObjectHash: true}); err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	m := metadataOf(t, "hashes", "broken")
	if err := os.Remove(config.ChunkHashToPath(m.ChunkHashes[0])); err != nil {
		t.Fatalf("remove chunk: %v", err)
	}

	backfill := newObjectHashBackfill(1)
	target := objectHashTarget{bucket: "hashes", key: "broken"}
	now := time.Now()

	backfill.process(context.Background(), target)
	if got := backfill.retries[target].attempts; got != 1 {
		t.Fatalf("attempts after first failure=%d want 1", got)
	}
	if due := backfill.dueRetries(now); len(due) != 0 {
		t.Fatalf("retry due immediately: %v", due)
	}

	for attempt := 2; attempt <= objectHashMaxAttempts; attempt++ {
		now = now.Add(time.Hour)
		due := backfill.dueRetries(now)
		if len(due) != 1 {
			t.Fatalf("attempt %d: due=%v want the broken target", attempt, due)
		}
		backfill.process(context.Background(), due[0])
	}

	if len(backfill.retries) != 0 {
		t.Fatalf("target retried past %d attempts: %+v", objectHashMaxAttempts, backfill.retries)
	}

	for i := 0; i < objectHashRetryCap+10; i++ {
		backfill.scheduleRetry(objectHashTarget{bucket: "hashes", key: fmt.Sprint(i)}, now)
	}
	if len(backfill.retries) != objectHashRetryCap {
		t.Fatalf("retry set size=%d want cap %d", len(backfill.retries), objectHashRetryCap)
	}
}

func TestIdlePacedWriterYieldsToForegroundWrites(t *testing.T) {
	backfill := &objectHashBackfill{}
	var sink bytes.Buffer
	w := &idlePacedWriter{ctx: context.Background(), backfill: backfill, dst: &sink, every: 4}

	if _, err := w.Write([]byte("abcd")); err != nil {
		t.Fatalf("first write: %v", err)
	}

	end := backfill.beginWrite()
	wrote := make(chan error, 1)
	go func() {
		_, err := w.Write([]byte("efgh"))
		wrote <- err
	}()

	select {
	case err := <-wrote:
		t.Fatalf("hash kept going during a foreground write: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	end()
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatalf("paced write: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hash never resumed after the foreground write")
	}
	if sink.String() != "abcdefgh" {
		t.Fatalf("hashed bytes=%q", sink.String())
	}
}

func TestBackfillLoopWakesForOverflowAfterIdle(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "hashes")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go StartObjectHashBackfill(ctx, done)
	t.Cleanup(func() {
		cancel()
		<-done
	})

	deadline := time.Now().Add(objectHashScanInterval + 5*time.Second)
	for hashBackfill.hasDeferredWork() {
		if time.Now().After(deadline) {
			t.Fatal("backfill never went idle after its startup scan")
		}
		time.Sleep(20 * time.Millisecond)
	}

	tests := []struct {
		name string
		key  string
		size int
	}{
		{name: "inline object parked while idle", key: "parked-inline", size: 300},
		{name: "chunked object parked while idle", key: "parked-chunked", size: storage.InlineMaxBytes + 300},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := hashTestBody(tt.size)
			hashBackfill.running.Store(false)
			_, err := PutObject(&PutObjectRequest{Bucket: "hashes", Key: tt.key, Body: bytes.NewReader(body), DeferObjectHash: true})
			hashBackfill.running.Store(true)
			hashBackfill.needsScan.Store(false)
			if err != nil {
				t.Fatalf("PutObject: %v", err)
			}

			hashBackfill.addOverflow(objectHashTarget{bucket: "hashes", key: tt.key})

			deadline := time.Now().Add(objectHashScanInterval + 5*time.Second)
			for metadataOf(t, "hashes", tt.key).ObjectHash != blake3Hex(body) {
				if time.Now().After(deadline) {
					t.Fatal("parked target not hashed by the idle loop")
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}
