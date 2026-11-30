package object

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/anclavehq/hangar/internal/service/gc"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func chunkHashesOf(t *testing.T, bucketName, key string) []string {
	t.Helper()
	meta, err := storage.GetMetadataFromBucket(bucketName, key)
	if err != nil {
		t.Fatalf("GetMetadataFromBucket %s/%s: %v", bucketName, key, err)
	}
	return meta.ChunkHashes
}

func TestOverwriteReleasesPreviousChunks(t *testing.T) {
	testutil.SetupServer(t)

	first := chunkedBody("first-")
	second := chunkedBody("second-")

	if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "k", Body: bytes.NewReader(first)}); err != nil {
		t.Fatalf("PutObject first: %v", err)
	}
	oldChunks := chunkHashesOf(t, "b", "k")

	if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "k", Body: bytes.NewReader(second)}); err != nil {
		t.Fatalf("PutObject second: %v", err)
	}

	collectGarbage(t)

	for _, h := range oldChunks {
		if chunkFileExists(t, h) {
			t.Errorf("chunk %s of the overwritten object leaked", h)
		}
	}
	if got := readObject(t, "b", "k"); !bytes.Equal(got, second) {
		t.Fatal("current object unreadable after GC")
	}
}

func TestConcurrentDeletesKeepDedupedChunks(t *testing.T) {
	testutil.SetupServer(t)

	body := chunkedBody("shared-")
	for _, key := range []string{"victim", "survivor"} {
		if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: key, Body: bytes.NewReader(body)}); err != nil {
			t.Fatalf("PutObject %s: %v", key, err)
		}
	}

	const deleters = 16
	var wg sync.WaitGroup
	for i := 0; i < deleters; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: "victim"})
			if err != nil && !errors.Is(err, ErrObjectNotFound) {
				t.Errorf("DeleteObject: %v", err)
			}
		}()
	}
	wg.Wait()

	collectGarbage(t)

	if got := readObject(t, "b", "survivor"); !bytes.Equal(got, body) {
		t.Fatal("deduped survivor lost data after concurrent deletes of its twin")
	}
}

func TestConcurrentUploadPartSameNumberKeepsWinner(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "mbucket")

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "mbucket", Key: "k"})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}

	twin := bytes.Repeat([]byte("twin-body-"), 200)
	if _, err := PutObject(&PutObjectRequest{Bucket: "mbucket", Key: "twin", Body: bytes.NewReader(twin)}); err != nil {
		t.Fatalf("PutObject twin: %v", err)
	}
	if _, err := UploadPart(&UploadPartRequest{
		Bucket: "mbucket", Key: "k", UploadID: init.UploadID, PartNumber: 1,
		Body: bytes.NewReader(twin),
	}); err != nil {
		t.Fatalf("UploadPart twin: %v", err)
	}

	const uploaders = 8
	bodies := make([][]byte, uploaders)
	var wg sync.WaitGroup
	for i := 0; i < uploaders; i++ {
		bodies[i] = bytes.Repeat([]byte(fmt.Sprintf("part-body-%02d-", i)), 200)
		wg.Add(1)
		go func(body []byte) {
			defer wg.Done()
			if _, err := UploadPart(&UploadPartRequest{
				Bucket: "mbucket", Key: "k", UploadID: init.UploadID, PartNumber: 1,
				Body: bytes.NewReader(body),
			}); err != nil {
				t.Errorf("UploadPart: %v", err)
			}
		}(bodies[i])
	}
	wg.Wait()

	collectGarbage(t)

	if got := readObject(t, "mbucket", "twin"); !bytes.Equal(got, twin) {
		t.Fatal("object sharing chunks with a replaced part lost data")
	}

	collectGarbage(t)

	if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "mbucket", Key: "k", UploadID: init.UploadID}); err != nil {
		t.Fatalf("CompleteMultipart: %v", err)
	}

	collectGarbage(t)

	got := readObject(t, "mbucket", "k")
	for _, b := range bodies {
		if bytes.Equal(got, b) {
			return
		}
	}
	t.Fatalf("completed object matches none of the uploaded bodies (%d bytes)", len(got))
}

func TestCompleteMultipartSubsetReleasesUnusedParts(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "mbucket")

	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "mbucket", Key: "k"})
	if err != nil {
		t.Fatalf("InitiateMultipart: %v", err)
	}

	parts := [][]byte{
		bytes.Repeat([]byte("one-"), 300),
		bytes.Repeat([]byte("two-"), 300),
		bytes.Repeat([]byte("three-"), 300),
	}
	for i, p := range parts {
		if _, err := UploadPart(&UploadPartRequest{
			Bucket: "mbucket", Key: "k", UploadID: init.UploadID, PartNumber: i + 1,
			Body: bytes.NewReader(p),
		}); err != nil {
			t.Fatalf("UploadPart %d: %v", i+1, err)
		}
	}

	unused, err := storage.GetMultipartPart("mbucket", "k", init.UploadID, 2)
	if err != nil {
		t.Fatalf("GetMultipartPart: %v", err)
	}

	if _, err := CompleteMultipart(&CompleteMultipartRequest{
		Bucket: "mbucket", Key: "k", UploadID: init.UploadID, Parts: []int{1, 3},
	}); err != nil {
		t.Fatalf("CompleteMultipart: %v", err)
	}

	collectGarbage(t)

	for _, h := range unused.ChunkHashes {
		if chunkFileExists(t, h) {
			t.Errorf("chunk %s of the unused part leaked", h)
		}
	}
	want := append(append([]byte(nil), parts[0]...), parts[2]...)
	if got := readObject(t, "mbucket", "k"); !bytes.Equal(got, want) {
		t.Fatal("completed object content mismatch")
	}
}

func TestAbortRacingCompleteNeverLeavesBrokenObject(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "mbucket")

	const rounds = 20
	for i := 0; i < rounds; i++ {
		key := fmt.Sprintf("k%02d", i)
		body := bytes.Repeat([]byte(fmt.Sprintf("race-%02d-", i)), 300)

		init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "mbucket", Key: key})
		if err != nil {
			t.Fatalf("InitiateMultipart: %v", err)
		}
		if _, err := UploadPart(&UploadPartRequest{
			Bucket: "mbucket", Key: key, UploadID: init.UploadID, PartNumber: 1,
			Body: bytes.NewReader(body),
		}); err != nil {
			t.Fatalf("UploadPart: %v", err)
		}
		ageAllChunks(t)

		var wg sync.WaitGroup
		var completeErr error
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, completeErr = CompleteMultipart(&CompleteMultipartRequest{Bucket: "mbucket", Key: key, UploadID: init.UploadID})
		}()
		go func() {
			defer wg.Done()
			if err := AbortMultipart(&AbortMultipartRequest{Bucket: "mbucket", Key: key, UploadID: init.UploadID}); err != nil && !errors.Is(err, ErrMultipartNotFound) {
				t.Errorf("AbortMultipart: %v", err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := gc.RunGarbageCollection(context.Background(), false); err != nil {
				t.Errorf("RunGarbageCollection: %v", err)
			}
		}()
		wg.Wait()

		collectGarbage(t)

		if completeErr != nil {
			if !errors.Is(completeErr, ErrMultipartNotFound) {
				t.Fatalf("CompleteMultipart: %v", completeErr)
			}
			continue
		}
		if got := readObject(t, "mbucket", key); !bytes.Equal(got, body) {
			t.Fatalf("round %d: completed object is broken", i)
		}
	}
}

type gatedReader struct {
	first   []byte
	served  int
	blocked chan struct{}
	release chan struct{}
}

func (g *gatedReader) Read(p []byte) (int, error) {
	if g.served < len(g.first) {
		n := copy(p, g.first[g.served:])
		g.served += n
		return n, nil
	}
	close(g.blocked)
	<-g.release
	return 0, io.EOF
}

func TestGCDuringPutKeepsDedupedChunk(t *testing.T) {
	testutil.SetupServer(t)

	payload := bytes.Repeat([]byte("D"), storage.InlineMaxBytes+1024)
	if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "old", Body: bytes.NewReader(payload)}); err != nil {
		t.Fatalf("PutObject old: %v", err)
	}
	hashes := chunkHashesOf(t, "b", "old")
	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: "old"}); err != nil {
		t.Fatalf("DeleteObject old: %v", err)
	}
	ageAllChunks(t)

	reader := &gatedReader{first: payload, blocked: make(chan struct{}), release: make(chan struct{})}
	putDone := make(chan error, 1)
	go func() {
		_, err := PutObject(&PutObjectRequest{Bucket: "b", Key: "new", Body: reader, ContentType: "application/octet-stream"})
		putDone <- err
	}()

	<-reader.blocked
	if _, err := gc.RunGarbageCollection(context.Background(), false); err != nil {
		t.Fatalf("RunGarbageCollection: %v", err)
	}
	close(reader.release)
	if err := <-putDone; err != nil {
		t.Fatalf("PutObject new: %v", err)
	}

	for _, h := range hashes {
		if !chunkFileExists(t, h) {
			t.Fatalf("chunk %s deduped by an in-flight PUT was collected", h)
		}
	}
	collectGarbage(t)
	if got := readObject(t, "b", "new"); !bytes.Equal(got, payload) {
		t.Fatal("object written during GC is unreadable")
	}
}

func TestConcurrentWritesAndGCNeverLoseCommittedData(t *testing.T) {
	tests := []struct {
		name string
		body func(seed string) []byte
	}{
		{name: "inline objects", body: func(seed string) []byte { return bytes.Repeat([]byte(seed), 250) }},
		{name: "chunked objects", body: chunkedBody},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runConcurrentWritesAndGC(t, tc.body)
		})
	}
}

func runConcurrentWritesAndGC(t *testing.T, makeBody func(seed string) []byte) {
	testutil.SetupServer(t)

	const contents = 6
	payloads := make([][]byte, contents)
	for i := range payloads {
		payloads[i] = makeBody(fmt.Sprintf("stress-%02d-", i))
		key := fmt.Sprintf("seed%02d", i)
		if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: key, Body: bytes.NewReader(payloads[i])}); err != nil {
			t.Fatalf("seed PutObject: %v", err)
		}
		if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: key}); err != nil {
			t.Fatalf("seed DeleteObject: %v", err)
		}
	}
	ageAllChunks(t)

	stop := make(chan struct{})
	gcDone := make(chan struct{})
	go func() {
		defer close(gcDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := gc.RunGarbageCollection(context.Background(), false); err != nil {
				t.Errorf("RunGarbageCollection: %v", err)
				return
			}
		}
	}()

	const writers = 6
	const iterations = 15
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				key := fmt.Sprintf("w%d", w)
				body := payloads[(w+i)%contents]
				if _, err := PutObject(&PutObjectRequest{Bucket: "b", Key: key, Body: bytes.NewReader(body)}); err != nil {
					t.Errorf("PutObject: %v", err)
					return
				}
				if i%3 == 0 {
					if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: key}); err != nil {
						t.Errorf("DeleteObject: %v", err)
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	<-gcDone

	collectGarbage(t)

	for w := 0; w < writers; w++ {
		key := fmt.Sprintf("w%d", w)
		want := payloads[(w+iterations-1)%contents]
		if got := readObject(t, "b", key); !bytes.Equal(got, want) {
			t.Errorf("object %s lost data under concurrent GC", key)
		}
	}
}

func TestVersionedPutFailureLeavesNoOrphanVersion(t *testing.T) {
	testutil.SetupServer(t)
	enableVersioning(t, "vbucket")

	storage.SetMetadataStore(refusingPointerStore{})
	t.Cleanup(func() { storage.SetMetadataStore(nil) })

	if _, err := PutObject(&PutObjectRequest{Bucket: "vbucket", Key: "k", Body: bytes.NewReader([]byte("payload"))}); err == nil {
		t.Fatal("PutObject succeeded with a failing metadata store, want error")
	}

	versions, err := storage.ListObjectVersions("vbucket", "k")
	if err != nil {
		t.Fatalf("ListObjectVersions: %v", err)
	}
	if len(versions) != 0 {
		t.Errorf("orphan version records after failed PUT: %d", len(versions))
	}
}

type refusingPointerStore struct{ storage.LocalMetadataStore }

func (refusingPointerStore) PutRaw(string, string, []byte) error {
	return errors.New("pointer write refused")
}
