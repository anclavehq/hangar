package s3

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
)

type countingChunkStore struct {
	storage.ChunkStore
	open atomic.Int64
}

type countedChunk struct {
	io.ReadCloser
	store  *countingChunkStore
	closed atomic.Bool
}

func (c *countedChunk) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.store.open.Add(-1)
	}
	return c.ReadCloser.Close()
}

func (s *countingChunkStore) OpenRaw(hash string) (io.ReadCloser, error) {
	rc, err := s.ChunkStore.OpenRaw(hash)
	if err != nil {
		return nil, err
	}

	s.open.Add(1)
	return &countedChunk{ReadCloser: rc, store: s}, nil
}

func TestS3GetClosesChunkReaderOnClientAbort(t *testing.T) {
	s := newS3TestServer(t)
	previousChunkSize := config.ServerConfig().Storage.ChunkSize
	config.ServerConfig().Storage.ChunkSize = 1 << 20
	t.Cleanup(func() { config.ServerConfig().Storage.ChunkSize = previousChunkSize })

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "abortbucket"}); err != nil {
		t.Fatalf("seed bucket: %v", err)
	}

	payload := bytes.Repeat([]byte("abort-me!"), (32<<20)/9)
	resp := s.do(t, http.MethodPut, "/abortbucket/big", "", payload)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status=%d", resp.StatusCode)
	}

	counting := &countingChunkStore{ChunkStore: storage.ActiveChunkStore()}
	storage.SetChunkStore(counting)
	t.Cleanup(func() { storage.SetChunkStore(counting.ChunkStore) })

	tests := []struct {
		name  string
		query string
		rng   string
	}{
		{name: "full object", query: ""},
		{name: "byte range", rng: "bytes=0-30000000"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := s.sign(t, http.MethodGet, "/abortbucket/big", tt.query, nil)
			if tt.rng != "" {
				req.Header.Set("Range", tt.rng)
			}

			baseline := counting.open.Load()

			conn, err := net.Dial("tcp", s.host)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}

			var head bytes.Buffer
			fmt.Fprintf(&head, "GET /abortbucket/big HTTP/1.1\r\nHost: %s\r\n", s.host)
			for _, name := range []string{"X-Amz-Date", "X-Amz-Content-Sha256", "Range"} {
				if v := req.Header.Get(name); v != "" {
					fmt.Fprintf(&head, "%s: %s\r\n", name, v)
				}
			}
			fmt.Fprintf(&head, "Authorization: %s\r\n\r\n", s.authorization(http.MethodGet, "/abortbucket/big", "", req.Header))
			if _, err := conn.Write(head.Bytes()); err != nil {
				t.Fatalf("write request: %v", err)
			}

			br := bufio.NewReader(conn)
			got, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatalf("read response: %v", err)
			}
			if got.StatusCode != http.StatusOK && got.StatusCode != http.StatusPartialContent {
				t.Fatalf("get status=%d", got.StatusCode)
			}
			if _, err := io.ReadFull(got.Body, make([]byte, 4096)); err != nil {
				t.Fatalf("read first bytes: %v", err)
			}
			if counting.open.Load() == baseline {
				t.Fatalf("expected a chunk to be open while streaming")
			}

			_ = conn.Close()

			deadline := time.Now().Add(5 * time.Second)
			for counting.open.Load() != baseline && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if n := counting.open.Load() - baseline; n != 0 {
				t.Fatalf("%d chunk reader(s) still open after the client aborted", n)
			}
		})
	}
}
