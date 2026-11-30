package storage

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"io"
	"slices"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/zeebo/blake3"
)

func ingestTestBody(size int) []byte {
	return bytes.Repeat([]byte("ingest without hash "), size/20+1)[:size]
}

func TestChunkObjectMatchesHashedChunking(t *testing.T) {
	tests := []struct {
		name string
		size int
	}{
		{name: "empty", size: 0},
		{name: "single chunk", size: 700},
		{name: "multi chunk", size: 5*1024 + 13},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			body := ingestTestBody(tc.size)

			hashedIDs, objectHash, hashedSize, err := ChunkAndHashOpts(bytes.NewReader(body), config.ChunksPath(), nil)
			if err != nil {
				t.Fatalf("ChunkAndHashOpts: %v", err)
			}
			ids, size, err := ChunkObject(bytes.NewReader(body), nil)
			if err != nil {
				t.Fatalf("ChunkObject: %v", err)
			}

			sum := blake3.Sum256(body)
			if objectHash != hex.EncodeToString(sum[:]) {
				t.Fatalf("object hash=%s want blake3(body)", objectHash)
			}
			if size != hashedSize || size != int64(tc.size) {
				t.Fatalf("size=%d hashed=%d want %d", size, hashedSize, tc.size)
			}
			if !slices.Equal(ids, hashedIDs) {
				t.Fatalf("chunk ids=%v want %v", ids, hashedIDs)
			}
		})
	}
}

func TestIngestObjectWithoutHashKeepsContent(t *testing.T) {
	tests := []struct {
		name       string
		size       int
		wantInline bool
	}{
		{name: "inline", size: 4096, wantInline: true},
		{name: "chunked", size: InlineMaxBytes + 1, wantInline: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			body := ingestTestBody(tc.size)

			ingested, err := IngestObjectWithoutHash(bytes.NewReader(body), nil, IngestGuard{})
			if err != nil {
				t.Fatalf("IngestObjectWithoutHash: %v", err)
			}
			defer UnpinChunks(ingested.ChunkIDs)

			if ingested.ObjectHash != "" {
				t.Fatalf("object hash computed: %s", ingested.ObjectHash)
			}
			if ingested.Size != int64(tc.size) {
				t.Fatalf("size=%d want %d", ingested.Size, tc.size)
			}
			if (ingested.Inline != nil) != tc.wantInline {
				t.Fatalf("inline=%v want %v", ingested.Inline != nil, tc.wantInline)
			}

			hashed, err := IngestObject(bytes.NewReader(body), nil, IngestGuard{})
			if err != nil {
				t.Fatalf("IngestObject: %v", err)
			}
			defer UnpinChunks(hashed.ChunkIDs)

			sum := blake3.Sum256(body)
			if hashed.ObjectHash != hex.EncodeToString(sum[:]) {
				t.Fatalf("hashed object hash=%s want blake3(body)", hashed.ObjectHash)
			}
		})
	}
}

func TestCompressionSkipsIncompressibleSample(t *testing.T) {
	random := func(size int) []byte {
		out := make([]byte, size)
		if _, err := rand.Read(out); err != nil {
			t.Fatalf("rand: %v", err)
		}
		return out
	}

	tests := []struct {
		name         string
		plain        []byte
		wantZstdFlag bool
	}{
		{name: "random above sample", plain: random(4 * compressionSampleBytes), wantZstdFlag: false},
		{name: "repetitive above sample", plain: ingestTestBody(4 * compressionSampleBytes), wantZstdFlag: true},
		{name: "random sample then repetitive", plain: append(random(compressionSampleBytes), make([]byte, 3*compressionSampleBytes)...), wantZstdFlag: false},
		{name: "repetitive below sample", plain: ingestTestBody(compressionSampleBytes / 2), wantZstdFlag: true},
		{name: "random below sample", plain: random(compressionSampleBytes / 2), wantZstdFlag: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			config.SetCompressionForTest(true)
			t.Cleanup(func() { config.SetCompressionForTest(false) })

			encoder, err := newChunkEncoder(nil)
			if err != nil {
				t.Fatalf("newChunkEncoder: %v", err)
			}
			defer encoder.release()

			frame := make([]byte, chunkHeaderLen+len(tc.plain))
			copy(frame[chunkHeaderLen:], tc.plain)

			encoded, err := encoder.encodeFrame(frame, 0)
			if err != nil {
				t.Fatalf("encodeFrame: %v", err)
			}

			if got := encoded[chunkFlagsOffset]&chunkFlagZstd != 0; got != tc.wantZstdFlag {
				t.Fatalf("zstd flag=%v want %v", got, tc.wantZstdFlag)
			}

			rc, err := openFramedPlainChunk("test", currentChunkLayout, io.NopCloser(bytes.NewReader(encoded)))
			if err != nil {
				t.Fatalf("openFramedPlainChunk: %v", err)
			}
			defer rc.Close()

			decoded, err := io.ReadAll(rc)
			if err != nil {
				t.Fatalf("read decoded chunk: %v", err)
			}
			if !bytes.Equal(decoded, tc.plain) {
				t.Fatal("decoded chunk differs from the original")
			}
		})
	}
}
