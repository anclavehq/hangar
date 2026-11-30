package storage

import (
	"bytes"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
)

var errBodyBroken = errors.New("body broken")

func useIngestPool(t *testing.T, slots int) *ingestBufferPool {
	t.Helper()

	pool := newIngestBufferPool(slots)
	original := activeIngestBuffers
	activeIngestBuffers = func() *ingestBufferPool { return pool }
	t.Cleanup(func() { activeIngestBuffers = original })
	return pool
}

func TestDigestReaderHashesWhatItReads(t *testing.T) {
	body := deterministicBytes(7, 3000)
	digest := md5.New()

	got, err := io.ReadAll(NewDigestReader(iotest.HalfReader(bytes.NewReader(body)), digest))
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	want := md5.Sum(body)
	if !bytes.Equal(got, body) || !bytes.Equal(digest.Sum(nil), want[:]) {
		t.Fatalf("digest reader altered the stream or its digest")
	}
}

func TestChunkObjectDigestsBodyWhileBuffersAreShared(t *testing.T) {
	readers := []struct {
		name string
		wrap func(io.Reader) io.Reader
	}{
		{name: "whole reads", wrap: func(r io.Reader) io.Reader { return r }},
		{name: "one byte reads", wrap: iotest.OneByteReader},
		{name: "half reads", wrap: iotest.HalfReader},
		{name: "data with eof", wrap: iotest.DataErrReader},
	}
	sizes := []int{0, 1, 1023, 1024, 1025, 7*1024 + 9}

	for _, rc := range readers {
		t.Run(rc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)
			pool := useIngestPool(t, 1)

			var wg sync.WaitGroup
			errs := make(chan error, 2*len(sizes))
			for i, size := range sizes {
				for copyIdx := 0; copyIdx < 2; copyIdx++ {
					body := deterministicBytes(byte(10*i+copyIdx+1), size)
					wg.Add(1)
					go func() {
						defer wg.Done()
						errs <- chunkAndCheckDigest(rc.wrap(bytes.NewReader(body)), body)
					}()
				}
			}
			wg.Wait()
			close(errs)

			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			if len(pool.tokens) != 0 {
				t.Fatalf("%d ingest slots leaked", len(pool.tokens))
			}
		})
	}
}

func chunkAndCheckDigest(r io.Reader, body []byte) error {
	digest := md5.New()

	ids, size, err := ChunkObject(NewDigestReader(r, digest), nil)
	UnpinChunks(ids)
	if err != nil {
		return fmt.Errorf("chunk %d byte body: %w", len(body), err)
	}

	want := md5.Sum(body)
	if size != int64(len(body)) || !bytes.Equal(digest.Sum(nil), want[:]) {
		return fmt.Errorf("%d byte body: size=%d, digest mismatch=%t", len(body), size, !bytes.Equal(digest.Sum(nil), want[:]))
	}
	return nil
}

func TestIngestObjectDigestsInlineAndChunkedBodies(t *testing.T) {
	tests := []struct {
		name string
		size int
	}{
		{name: "inline", size: 100},
		{name: "chunked past the inline probe", size: InlineMaxBytes + 3*1024 + 5},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)
			body := deterministicBytes(3, tc.size)
			digest := md5.New()

			ingested, err := IngestObject(NewDigestReader(bytes.NewReader(body), digest), nil, IngestGuard{})
			if err != nil {
				t.Fatalf("IngestObject: %v", err)
			}
			UnpinChunks(ingested.ChunkIDs)

			want := md5.Sum(body)
			if !bytes.Equal(digest.Sum(nil), want[:]) {
				t.Fatalf("digest does not match the %d byte body", tc.size)
			}
		})
	}
}

func TestChunkObjectReportsBodyErrorAtChunkBoundary(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)
	useIngestPool(t, 1)

	body := io.MultiReader(bytes.NewReader(distinctChunkBody(2)), iotest.ErrReader(errBodyBroken))

	ids, _, err := ChunkObject(NewDigestReader(body, md5.New()), nil)
	UnpinChunks(ids)
	if !errors.Is(err, errBodyBroken) {
		t.Fatalf("err=%v want %v", err, errBodyBroken)
	}
}

type gatedReader struct {
	r      io.Reader
	read   int
	gateAt int
	gate   <-chan struct{}
}

func (g *gatedReader) Read(p []byte) (int, error) {
	if g.read >= g.gateAt && g.gate != nil {
		select {
		case <-g.gate:
		case <-time.After(30 * time.Second):
			return 0, errors.New("gate never opened: a waiting upload could not take its turn")
		}
		g.gate = nil
	}

	if g.gate != nil {
		p = p[:min(len(p), g.gateAt-g.read)]
	}
	n, err := g.r.Read(p)
	g.read += n
	return n, err
}

func TestChunkObjectSharesBuffersBetweenUploadsChunkByChunk(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, false)
	pool := useIngestPool(t, 1)

	chunkSize := config.ChunkSize()
	otherDone := make(chan struct{})
	long := &gatedReader{r: bytes.NewReader(distinctChunkBody(6)), gateAt: 2 * chunkSize, gate: otherDone}

	longErr := make(chan error, 1)
	go func() {
		ids, _, err := ChunkObject(long, nil)
		UnpinChunks(ids)
		longErr <- err
	}()

	deadline := time.Now().Add(5 * time.Second)
	for len(pool.tokens) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	ids, _, err := ChunkObject(bytes.NewReader(deterministicBytes(99, chunkSize)), nil)
	UnpinChunks(ids)
	if err != nil {
		t.Fatalf("short upload: %v", err)
	}
	close(otherDone)

	if err := <-longErr; err != nil {
		t.Fatalf("long upload: %v", err)
	}
}
