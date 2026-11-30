package object

import (
	"bytes"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/scrub"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/anclavehq/hangar/pkg/crypto"
	"github.com/klauspost/compress/zstd"
	"github.com/zeebo/blake3"
)

type legacyObject struct {
	parts      [][]byte
	compressed bool
	sse        *SSERequest
	framedV1   bool
}

const (
	v1FlagZstd   byte = 1 << 0
	v1FlagSealed byte = 1 << 1
)

func v1Header(flags byte) []byte {
	return []byte{'H', 'G', 'C', 1, flags}
}

func legacyCompress(t *testing.T, plain []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	defer enc.Close()
	return enc.EncodeAll(plain, nil)
}

func writeLegacyChunkFile(t *testing.T, id string, stored []byte) {
	t.Helper()
	path := config.ChunkHashToPath(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, stored, 0o644); err != nil {
		t.Fatalf("write legacy chunk: %v", err)
	}
}

func commitLegacyObject(t *testing.T, bucketName, key string, obj legacyObject) []byte {
	t.Helper()

	chunkSize := config.ChunkSize()
	m := &storage.Metadatas{Key: key, ETag: `"legacy"`, ContentType: "application/octet-stream", CreatedAt: nowMillis()}

	var sealKey, noncePrefix []byte
	if obj.sse != nil {
		salt := randBytes(t, crypto.SaltSize)
		noncePrefix = randBytes(t, crypto.NoncePrefixLen)
		derived, err := crypto.DeriveKey(obj.sse.CustomerKey, salt, []byte(hkdfInfoC))
		if err != nil {
			t.Fatalf("derive: %v", err)
		}
		sealKey = derived
		m.SSEAlgorithm = SSEAlgoC
		m.SSECustomerKeyMD5 = obj.sse.CustomerKeyMD5
		m.SSESalt = salt
		m.SSENoncePrefix = noncePrefix
	}

	var all []byte
	for p, part := range obj.parts {
		count := 0
		for off := 0; off < len(part); off += chunkSize {
			plain := part[off:min(off+chunkSize, len(part))]
			body := plain
			if obj.compressed {
				body = legacyCompress(t, plain)
			}

			var flags byte
			if obj.compressed {
				flags |= v1FlagZstd
			}

			stored := body
			if obj.framedV1 && sealKey == nil {
				stored = append(v1Header(flags), body...)
			}

			digest := blake3.Sum256(plain)
			if sealKey != nil {
				nonce, err := crypto.ChunkNonce(noncePrefix, storage.ChunkNonceIdx(uint16(p+1), uint64(count)))
				if err != nil {
					t.Fatalf("nonce: %v", err)
				}

				var aad []byte
				if obj.framedV1 {
					aad = v1Header(flags | v1FlagSealed)
				}

				stored, err = crypto.Seal(sealKey, nonce, body, aad)
				if err != nil {
					t.Fatalf("seal: %v", err)
				}
				stored = append(aad, stored...)
				digest = blake3.Sum256(stored)
			}

			id := hex.EncodeToString(digest[:])
			if obj.framedV1 {
				id += ".v1"
			}
			writeLegacyChunkFile(t, id, stored)
			m.ChunkHashes = append(m.ChunkHashes, id)
			count++
		}

		all = append(all, part...)
		if len(obj.parts) > 1 {
			m.PartSizes = append(m.PartSizes, int64(len(part)))
			if sealKey != nil {
				m.SSEPartNumbers = append(m.SSEPartNumbers, p+1)
				m.SSEPartChunkCounts = append(m.SSEPartChunkCounts, count)
			}
		}
	}
	m.Size = int64(len(all))

	if err := storage.CommitObject(storage.ObjectCommit{Bucket: bucketName, Current: m}); err != nil {
		t.Fatalf("commit legacy object: %v", err)
	}
	return all
}

func readRange(t *testing.T, bucketName, key string, sse *SSERequest, start, length int64) []byte {
	t.Helper()
	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}

	pos := LocateChunk(m, start, int64(config.ChunkSize()))
	cr, err := NewChunkReaderAtWithSSE(m, pos.Index, sse)
	if err != nil {
		t.Fatalf("reader: %v", err)
	}
	defer cr.Close()

	if err := cr.SkipBytes(pos.Offset); err != nil {
		t.Fatalf("skip: %v", err)
	}
	out, err := io.ReadAll(io.LimitReader(cr, length))
	if err != nil {
		t.Fatalf("read range: %v", err)
	}
	return out
}

func TestLegacyChunkObjectsSurviveCompressionFlip(t *testing.T) {
	customer := customerSSE(t, randBytes(t, 32))
	single := [][]byte{bytes.Repeat([]byte("legacy single part object "), 150)}
	multi := [][]byte{bytes.Repeat([]byte("first part "), 230), bytes.Repeat([]byte("second part "), 170)}

	tests := []struct {
		name string
		obj  legacyObject
	}{
		{name: "plain raw single part", obj: legacyObject{parts: single}},
		{name: "plain compressed single part", obj: legacyObject{parts: single, compressed: true}},
		{name: "plain raw multipart", obj: legacyObject{parts: multi}},
		{name: "plain compressed multipart", obj: legacyObject{parts: multi, compressed: true}},
		{name: "sse raw single part", obj: legacyObject{parts: single, sse: customer}},
		{name: "sse compressed single part", obj: legacyObject{parts: single, compressed: true, sse: customer}},
		{name: "sse raw multipart", obj: legacyObject{parts: multi, sse: customer}},
		{name: "sse compressed multipart", obj: legacyObject{parts: multi, compressed: true, sse: customer}},
		{name: "v1 plain raw single part", obj: legacyObject{parts: single, framedV1: true}},
		{name: "v1 plain compressed multipart", obj: legacyObject{parts: multi, compressed: true, framedV1: true}},
		{name: "v1 sse raw single part", obj: legacyObject{parts: single, sse: customer, framedV1: true}},
		{name: "v1 sse compressed multipart", obj: legacyObject{parts: multi, compressed: true, sse: customer, framedV1: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "legacy")
			config.SetCompressionForTest(tc.obj.compressed)
			want := commitLegacyObject(t, "legacy", "obj", tc.obj)

			for _, compression := range []bool{tc.obj.compressed, !tc.obj.compressed} {
				config.SetCompressionForTest(compression)

				got, err := GetObject(&GetObjectRequest{Bucket: "legacy", Key: "obj", SSE: tc.obj.sse})
				if err != nil {
					t.Fatalf("compression=%v: GetObject: %v", compression, err)
				}
				body, err := io.ReadAll(got.Reader)
				if err != nil {
					t.Fatalf("compression=%v: read: %v", compression, err)
				}
				if !bytes.Equal(body, want) {
					t.Fatalf("compression=%v: got %d bytes, want %d", compression, len(body), len(want))
				}

				start := int64(len(want)) - 1500
				if r := readRange(t, "legacy", "obj", tc.obj.sse, start, 700); !bytes.Equal(r, want[start:start+700]) {
					t.Fatalf("compression=%v: range read mismatch", compression)
				}

				stats, err := scrub.Run(scrub.Opts{DryRun: true})
				if err != nil {
					t.Fatalf("compression=%v: scrub: %v", compression, err)
				}
				if stats.Corrupted != 0 || stats.MissingFiles != 0 || stats.DanglingRefs != 0 {
					t.Fatalf("compression=%v: scrub stats %+v, want clean", compression, stats)
				}
			}
		})
	}
}

func TestNewObjectsSurviveCompressionFlip(t *testing.T) {
	customer := customerSSE(t, randBytes(t, 32))

	tests := []struct {
		name     string
		sse      *SSERequest
		compress bool
	}{
		{name: "plain written compressed", compress: true},
		{name: "plain written raw", compress: false},
		{name: "sse written compressed", sse: customer, compress: true},
		{name: "sse written raw", sse: customer, compress: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "fresh")
			config.SetCompressionForTest(tc.compress)

			want := append(bytes.Repeat([]byte("compressible "), 300), randBytes(t, 2000)...)
			if _, err := PutObject(&PutObjectRequest{Bucket: "fresh", Key: "obj", Body: bytes.NewReader(want), ContentType: "application/octet-stream", SSE: tc.sse}); err != nil {
				t.Fatalf("PutObject: %v", err)
			}

			config.SetCompressionForTest(!tc.compress)

			got, err := GetObject(&GetObjectRequest{Bucket: "fresh", Key: "obj", SSE: tc.sse})
			if err != nil {
				t.Fatalf("GetObject: %v", err)
			}
			body, err := io.ReadAll(got.Reader)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !bytes.Equal(body, want) {
				t.Fatalf("got %d bytes, want %d", len(body), len(want))
			}

			stats, err := scrub.Run(scrub.Opts{DryRun: true})
			if err != nil {
				t.Fatalf("scrub: %v", err)
			}
			if stats.Corrupted != 0 || stats.MissingFiles != 0 {
				t.Fatalf("scrub stats %+v, want clean", stats)
			}
		})
	}
}
