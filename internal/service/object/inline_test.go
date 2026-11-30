package object

import (
	"bytes"
	"crypto/md5"
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func countChunkFiles(t *testing.T) int {
	t.Helper()

	count := 0
	err := filepath.WalkDir(config.ChunksPath(), func(path string, d fs.DirEntry, err error) error {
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

func putInline(t *testing.T, bucketName, key string, body []byte, sse *SSERequest) *PutObjectResponse {
	t.Helper()

	resp, err := PutObject(&PutObjectRequest{Bucket: bucketName, Key: key, Body: bytes.NewReader(body), ContentType: "application/octet-stream", SSE: sse})
	if err != nil {
		t.Fatalf("PutObject %s/%s: %v", bucketName, key, err)
	}
	return resp
}

func readWith(t *testing.T, req *GetObjectRequest) []byte {
	t.Helper()

	got, err := GetObject(req)
	if err != nil {
		t.Fatalf("GetObject %s/%s@%s: %v", req.Bucket, req.Key, req.VersionID, err)
	}
	data, err := io.ReadAll(got.Reader)
	if err != nil {
		t.Fatalf("read %s/%s: %v", req.Bucket, req.Key, err)
	}
	return data
}

func metadataOf(t *testing.T, bucketName, key string) *storage.Metadatas {
	t.Helper()

	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if err != nil {
		t.Fatalf("metadata %s/%s: %v", bucketName, key, err)
	}
	return m
}

func TestPutObjectInlineThreshold(t *testing.T) {
	tests := []struct {
		name       string
		size       int
		wantInline bool
		wantChunks bool
	}{
		{name: "empty object has no payload", size: 0},
		{name: "small object is inline", size: 4 << 10, wantInline: true},
		{name: "object at the threshold is inline", size: storage.InlineMaxBytes, wantInline: true},
		{name: "object above the threshold is chunked", size: storage.InlineMaxBytes + 1, wantChunks: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)

			body := randBytes(t, tc.size)
			resp := putInline(t, "b", "k", body, nil)

			m := metadataOf(t, "b", "k")
			if gotInline := m.InlineID != ""; gotInline != tc.wantInline {
				t.Fatalf("inline=%v want %v", gotInline, tc.wantInline)
			}
			if gotChunks := len(m.ChunkHashes) > 0; gotChunks != tc.wantChunks {
				t.Fatalf("chunks=%d want chunked=%v", len(m.ChunkHashes), tc.wantChunks)
			}
			if files := countChunkFiles(t); (files > 0) != tc.wantChunks {
				t.Fatalf("chunk files=%d want chunked=%v", files, tc.wantChunks)
			}

			sum := md5.Sum(body)
			if want := quotedETag(sum[:]); resp.ETag != want {
				t.Fatalf("etag=%s want %s", resp.ETag, want)
			}
			if want := blake3Hex(body); resp.ObjectHash != want {
				t.Fatalf("object hash=%s want %s", resp.ObjectHash, want)
			}
			if got := readObject(t, "b", "k"); !bytes.Equal(got, body) {
				t.Fatalf("read back %d bytes want %d", len(got), len(body))
			}
		})
	}
}

func TestInlineObjectSSERoundTrip(t *testing.T) {
	customer := customerSSE(t, randBytes(t, 32))
	other := customerSSE(t, randBytes(t, 32))

	tests := []struct {
		name     string
		sse      *SSERequest
		compress bool
	}{
		{name: "sse-c raw", sse: customer},
		{name: "sse-c compressed", sse: customer, compress: true},
		{name: "sse-s3 raw", sse: &SSERequest{Algorithm: SSEAlgoS3}},
		{name: "sse-s3 compressed", sse: &SSERequest{Algorithm: SSEAlgoS3}, compress: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setMaster(t)
			config.SetCompressionForTest(tc.compress)

			body := append(bytes.Repeat([]byte("inline sealed "), 400), randBytes(t, 512)...)
			putInline(t, "b", "k", body, tc.sse)

			if m := metadataOf(t, "b", "k"); m.InlineID == "" {
				t.Fatal("object not stored inline")
			}

			config.SetCompressionForTest(!tc.compress)

			if got := readWith(t, &GetObjectRequest{Bucket: "b", Key: "k", SSE: tc.sse}); !bytes.Equal(got, body) {
				t.Fatalf("round trip: got %d bytes want %d", len(got), len(body))
			}
			if got := readRange(t, "b", "k", tc.sse, 1000, 2000); !bytes.Equal(got, body[1000:3000]) {
				t.Fatal("sealed inline range mismatch")
			}

			if tc.sse.Algorithm == SSEAlgoC {
				if _, err := GetObject(&GetObjectRequest{Bucket: "b", Key: "k", SSE: other}); err == nil {
					t.Fatal("inline SSE-C object readable with the wrong key")
				}
			}
		})
	}
}

func TestInlineObjectRanges(t *testing.T) {
	testutil.SetupServer(t)

	body := randBytes(t, 100<<10)
	putInline(t, "b", "k", body, nil)

	tests := []struct {
		name          string
		start, length int64
	}{
		{name: "prefix", start: 0, length: 10},
		{name: "middle", start: 4097, length: 50000},
		{name: "suffix", start: int64(len(body)) - 17, length: 17},
		{name: "whole", start: 0, length: int64(len(body))},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := readRange(t, "b", "k", nil, tc.start, tc.length); !bytes.Equal(got, body[tc.start:tc.start+tc.length]) {
				t.Fatalf("range %d+%d mismatch", tc.start, tc.length)
			}
		})
	}
}

func TestInlineVersionsOwnTheirData(t *testing.T) {
	testutil.SetupServer(t)
	enableVersioning(t, "vbucket")

	first := []byte("first inline version")
	second := []byte("second inline version")
	v1 := putInline(t, "vbucket", "k", first, nil)
	v2 := putInline(t, "vbucket", "k", second, nil)

	if got := readWith(t, &GetObjectRequest{Bucket: "vbucket", Key: "k", VersionID: v1.VersionID}); !bytes.Equal(got, first) {
		t.Fatalf("v1=%q want %q", got, first)
	}
	if got := readObject(t, "vbucket", "k"); !bytes.Equal(got, second) {
		t.Fatalf("current=%q want %q", got, second)
	}

	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "vbucket", Key: "k", VersionID: v2.VersionID}); err != nil {
		t.Fatalf("delete v2: %v", err)
	}

	stats := collectGarbage(t)
	if stats.DeletedInline != 1 {
		t.Fatalf("deleted inline payloads=%d want 1", stats.DeletedInline)
	}
	if got := readObject(t, "vbucket", "k"); !bytes.Equal(got, first) {
		t.Fatalf("promoted current=%q want %q", got, first)
	}
}

func TestInlineCopyStaysInline(t *testing.T) {
	customer := customerSSE(t, randBytes(t, 32))

	tests := []struct {
		name   string
		srcSSE *SSERequest
		dstSSE *SSERequest
	}{
		{name: "plain to plain"},
		{name: "plain to sse-c", dstSSE: customer},
		{name: "sse-c to plain", srcSSE: customer},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "copies")

			body := []byte("copy me while staying inline")
			putInline(t, "copies", "src", body, tc.srcSSE)

			if _, err := CopyObject(&CopyObjectRequest{SrcBucket: "copies", SrcKey: "src", DstBucket: "copies", DstKey: "dst", SrcSSE: tc.srcSSE, DstSSE: tc.dstSSE}); err != nil {
				t.Fatalf("CopyObject: %v", err)
			}

			src, dst := metadataOf(t, "copies", "src"), metadataOf(t, "copies", "dst")
			if dst.InlineID == "" || len(dst.ChunkHashes) != 0 {
				t.Fatalf("copy not inline: inline_id=%q chunks=%d", dst.InlineID, len(dst.ChunkHashes))
			}
			if dst.InlineID == src.InlineID {
				t.Fatal("copy shares the source inline payload")
			}

			if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "copies", Key: "src"}); err != nil {
				t.Fatalf("delete source: %v", err)
			}
			collectGarbage(t)

			if got := readWith(t, &GetObjectRequest{Bucket: "copies", Key: "dst", SSE: tc.dstSSE}); !bytes.Equal(got, body) {
				t.Fatalf("copy after source delete=%q want %q", got, body)
			}
		})
	}
}

func TestInlineMetadataUpdatesKeepData(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T)
	}{
		{name: "tagging", mutate: func(t *testing.T) {
			if err := PutObjectTagging("b", "k", "", []storage.Tag{{Key: "team", Value: "storage"}}); err != nil {
				t.Fatalf("PutObjectTagging: %v", err)
			}
		}},
		{name: "tag removal", mutate: func(t *testing.T) {
			if err := DeleteObjectTagging("b", "k", ""); err != nil {
				t.Fatalf("DeleteObjectTagging: %v", err)
			}
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)

			body := []byte("tag me but keep my bytes")
			putInline(t, "b", "k", body, nil)

			tc.mutate(t)
			collectGarbage(t)

			if m := metadataOf(t, "b", "k"); m.InlineID == "" {
				t.Fatal("metadata update dropped the inline payload reference")
			}
			if got := readObject(t, "b", "k"); !bytes.Equal(got, body) {
				t.Fatalf("after update=%q want %q", got, body)
			}
		})
	}
}

func TestOverwrittenInlinePayloadIsCollected(t *testing.T) {
	testutil.SetupServer(t)

	putInline(t, "b", "k", []byte("old inline body"), nil)
	putInline(t, "b", "k", []byte("new inline body"), nil)
	putInline(t, "b", "gone", []byte("deleted inline body"), nil)

	if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "b", Key: "gone"}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}

	stats := collectGarbage(t)
	if stats.InlinePayloads != 3 || stats.DeletedInline != 2 {
		t.Fatalf("inline payloads=%d deleted=%d want 3 and 2", stats.InlinePayloads, stats.DeletedInline)
	}
	if got := readObject(t, "b", "k"); !bytes.Equal(got, []byte("new inline body")) {
		t.Fatalf("current=%q", got)
	}

	if again := collectGarbage(t); again.InlinePayloads != 1 || again.DeletedInline != 0 {
		t.Fatalf("second sweep payloads=%d deleted=%d want 1 and 0", again.InlinePayloads, again.DeletedInline)
	}
}

func TestChunkReaderViewInline(t *testing.T) {
	customer := customerSSE(t, randBytes(t, 32))

	tests := []struct {
		name       string
		size       int
		sse        *SSERequest
		compress   bool
		wantInline bool
	}{
		{name: "plain inline object", size: 4 << 10, wantInline: true},
		{name: "compressed inline object", size: 4 << 10, compress: true, wantInline: true},
		{name: "sse-s3 inline object", size: 4 << 10, sse: &SSERequest{Algorithm: SSEAlgoS3}, wantInline: true},
		{name: "sse-c inline object", size: 4 << 10, sse: customer, compress: true, wantInline: true},
		{name: "chunked object is not viewed", size: storage.InlineMaxBytes + 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setMaster(t)
			config.SetCompressionForTest(tc.compress)

			body := append(bytes.Repeat([]byte("view inline "), tc.size/24), randBytes(t, tc.size-tc.size/24*12)...)
			putInline(t, "b", "k", body, tc.sse)

			reader, err := NewChunkReaderAtWithSSE(metadataOf(t, "b", "k"), 0, tc.sse)
			if err != nil {
				t.Fatalf("open reader: %v", err)
			}

			var viewed []byte
			inline, err := reader.ViewInline(func(plain []byte) error {
				viewed = bytes.Clone(plain)
				return nil
			})
			if err != nil {
				t.Fatalf("view inline: %v", err)
			}
			if inline != tc.wantInline {
				t.Fatalf("inline=%v want %v", inline, tc.wantInline)
			}
			if !tc.wantInline {
				if viewed != nil {
					t.Fatal("callback ran for a chunked object")
				}
				return
			}
			if !bytes.Equal(viewed, body) {
				t.Fatalf("viewed %d bytes want %d", len(viewed), len(body))
			}
		})
	}
}

func TestChunkReaderViewInlineReportsMissingPayload(t *testing.T) {
	testutil.SetupServer(t)

	putInline(t, "b", "k", randBytes(t, 1024), nil)
	m := metadataOf(t, "b", "k")
	m.InlineID = "00000000000000000000000000000000"

	inline, err := NewChunkReaderAt(m, 0).ViewInline(func([]byte) error {
		t.Fatal("callback ran without a payload")
		return nil
	})
	if !inline {
		t.Fatal("inline object not recognised")
	}
	if !errors.Is(err, storage.ErrInlinePayloadNotFound) {
		t.Fatalf("err=%v want ErrInlinePayloadNotFound", err)
	}
}
