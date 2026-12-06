package storage

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/testutil"
	"github.com/anclavehq/hangar/pkg/crypto"
	"github.com/klauspost/compress/zstd"
	"github.com/zeebo/blake3"
)

type chunkPayloadKind int

const (
	payloadCompressible chunkPayloadKind = iota
	payloadRandom
	payloadZstdFrame
)

func chunkTestPayload(t *testing.T, kind chunkPayloadKind, size int) []byte {
	t.Helper()

	switch kind {
	case payloadRandom:
		out := make([]byte, size)
		if _, err := rand.Read(out); err != nil {
			t.Fatalf("rand: %v", err)
		}
		return out
	case payloadZstdFrame:
		enc, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatalf("zstd writer: %v", err)
		}
		defer enc.Close()
		frame := enc.EncodeAll(bytes.Repeat([]byte("user supplied zstd archive "), 20), nil)
		if len(frame) > size {
			t.Fatalf("zstd frame %d bytes exceeds chunk size %d", len(frame), size)
		}
		return frame
	default:
		return deterministicBytes(0x21, size)
	}
}

func testEncryptParams(t *testing.T) *EncryptParams {
	t.Helper()
	key := make([]byte, crypto.KeySize)
	prefix := make([]byte, crypto.NoncePrefixLen)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand key: %v", err)
	}
	if _, err := rand.Read(prefix); err != nil {
		t.Fatalf("rand prefix: %v", err)
	}
	return &EncryptParams{Key: key, NoncePrefix: prefix, PartNumber: 1}
}

func readChunkFile(t *testing.T, id string) []byte {
	t.Helper()
	data, err := os.ReadFile(config.ChunkHashToPath(id))
	if err != nil {
		t.Fatalf("read chunk file %s: %v", id, err)
	}
	return data
}

func readChunk(t *testing.T, id string, enc *EncryptParams, idx uint64, expectedLen int64) []byte {
	t.Helper()

	var rc io.ReadCloser
	var err error
	if enc == nil {
		rc, err = OpenChunk(id)
	} else {
		aead, aeadErr := crypto.NewAEAD(enc.Key)
		if aeadErr != nil {
			t.Fatalf("aead: %v", aeadErr)
		}
		nonce, nErr := crypto.ChunkNonce(enc.NoncePrefix, ChunkNonceIdx(enc.PartNumber, idx))
		if nErr != nil {
			t.Fatalf("nonce: %v", nErr)
		}
		rc, err = OpenSealedChunk(id, aead, nonce, expectedLen)
	}
	if err != nil {
		t.Fatalf("open chunk %s: %v", id, err)
	}
	defer rc.Close()

	out, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read chunk %s: %v", id, err)
	}
	return out
}

func TestChunkEncodingIsPerChunk(t *testing.T) {
	tests := []struct {
		name          string
		kind          chunkPayloadKind
		sealed        bool
		writeCompress bool
		readCompress  bool
		wantZstd      bool
	}{
		{name: "compressible written compressed read with compression off", kind: payloadCompressible, writeCompress: true, readCompress: false, wantZstd: true},
		{name: "compressible written raw read with compression on", kind: payloadCompressible, writeCompress: false, readCompress: true, wantZstd: false},
		{name: "random data stays raw when compression does not pay", kind: payloadRandom, writeCompress: true, readCompress: true, wantZstd: false},
		{name: "raw zstd frame is never decoded", kind: payloadZstdFrame, writeCompress: false, readCompress: true, wantZstd: false},
		{name: "sealed compressible flips off", kind: payloadCompressible, sealed: true, writeCompress: true, readCompress: false, wantZstd: true},
		{name: "sealed raw flips on", kind: payloadCompressible, sealed: true, writeCompress: false, readCompress: true, wantZstd: false},
		{name: "sealed raw zstd frame is never decoded", kind: payloadZstdFrame, sealed: true, writeCompress: false, readCompress: true, wantZstd: false},
		{name: "sealed random stays raw", kind: payloadRandom, sealed: true, writeCompress: true, readCompress: true, wantZstd: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, tc.writeCompress)

			data := chunkTestPayload(t, tc.kind, 1024)
			var enc *EncryptParams
			if tc.sealed {
				enc = testEncryptParams(t)
			}

			ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(data), config.ChunksPath(), enc)
			if err != nil {
				t.Fatalf("ChunkAndHashOpts: %v", err)
			}
			UnpinChunks(ids)
			if len(ids) != 1 {
				t.Fatalf("chunks=%d want 1", len(ids))
			}

			stored := readChunkFile(t, ids[0])
			flags, err := parseChunkHeader(currentChunkLayout, stored)
			if err != nil {
				t.Fatalf("parse header: %v", err)
			}
			if got := flags&chunkFlagZstd != 0; got != tc.wantZstd {
				t.Fatalf("zstd flag=%v want %v", got, tc.wantZstd)
			}
			if got := flags&chunkFlagSealed != 0; got != tc.sealed {
				t.Fatalf("sealed flag=%v want %v", got, tc.sealed)
			}

			config.SetCompressionForTest(tc.readCompress)

			if got := readChunk(t, ids[0], enc, 0, int64(len(data))); !bytes.Equal(got, data) {
				t.Fatalf("read back %d bytes, want the %d written", len(got), len(data))
			}
			if !VerifyStoredChunk(ids[0], stored) {
				t.Fatal("stored chunk failed verification after flipping compression")
			}
		})
	}
}

func TestSealedChunkHeaderIsAuthenticated(t *testing.T) {
	testutil.SetupDB(t)
	setupChunker(t, true)

	enc := testEncryptParams(t)
	data := chunkTestPayload(t, payloadCompressible, 1024)

	ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(data), config.ChunksPath(), enc)
	if err != nil {
		t.Fatalf("ChunkAndHashOpts: %v", err)
	}
	UnpinChunks(ids)

	path := config.ChunkHashToPath(ids[0])
	stored := readChunkFile(t, ids[0])
	stored[chunkFlagsOffset] ^= chunkFlagZstd
	if err := os.WriteFile(path, stored, 0o644); err != nil {
		t.Fatalf("rewrite chunk: %v", err)
	}

	aead, _ := crypto.NewAEAD(enc.Key)
	nonce, _ := crypto.ChunkNonce(enc.NoncePrefix, ChunkNonceIdx(1, 0))
	if _, err := OpenSealedChunk(ids[0], aead, nonce, int64(len(data))); !errors.Is(err, crypto.ErrAuthFailed) {
		t.Fatalf("open tampered chunk: err=%v want ErrAuthFailed", err)
	}
	if VerifyStoredChunk(ids[0], stored) {
		t.Fatal("tampered sealed chunk passed verification")
	}
}

func writeLegacyChunk(t *testing.T, id string, stored []byte) {
	t.Helper()
	path := config.ChunkHashToPath(id)
	dirs := dirSyncSet{}
	if err := writeChunkRaw(path, stored, dirs); err != nil {
		t.Fatalf("write legacy chunk: %v", err)
	}
}

func legacyZstd(t *testing.T, plain []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	defer enc.Close()
	return enc.EncodeAll(plain, nil)
}

func TestLegacyChunksStayReadable(t *testing.T) {
	tests := []struct {
		name       string
		kind       chunkPayloadKind
		sealed     bool
		compressed bool
	}{
		{name: "plain raw", kind: payloadCompressible},
		{name: "plain compressed", kind: payloadCompressible, compressed: true},
		{name: "plain raw zstd frame", kind: payloadZstdFrame},
		{name: "plain compressed random", kind: payloadRandom, compressed: true},
		{name: "sealed raw", kind: payloadCompressible, sealed: true},
		{name: "sealed compressed", kind: payloadCompressible, sealed: true, compressed: true},
		{name: "sealed raw zstd frame", kind: payloadZstdFrame, sealed: true},
		{name: "sealed compressed random", kind: payloadRandom, sealed: true, compressed: true},
	}

	for _, tc := range tests {
		for _, readCompress := range []bool{true, false} {
			t.Run(tc.name, func(t *testing.T) {
				testutil.SetupDB(t)
				setupChunker(t, readCompress)

				data := chunkTestPayload(t, tc.kind, 1024)
				body := data
				if tc.compressed {
					body = legacyZstd(t, data)
				}

				var enc *EncryptParams
				var id string
				stored := body
				if tc.sealed {
					enc = testEncryptParams(t)
					nonce, _ := crypto.ChunkNonce(enc.NoncePrefix, ChunkNonceIdx(1, 0))
					sealed, err := crypto.Seal(enc.Key, nonce, body, nil)
					if err != nil {
						t.Fatalf("seal: %v", err)
					}
					stored = sealed
					sum := blake3.Sum256(sealed)
					id = hex.EncodeToString(sum[:])
				} else {
					sum := blake3.Sum256(data)
					id = hex.EncodeToString(sum[:])
				}
				writeLegacyChunk(t, id, stored)

				if got := readChunk(t, id, enc, 0, int64(len(data))); !bytes.Equal(got, data) {
					t.Fatalf("compression=%v: read back %d bytes, want %d", readCompress, len(got), len(data))
				}
				if !VerifyStoredChunk(id, stored) {
					t.Fatalf("compression=%v: legacy chunk failed verification", readCompress)
				}
			})
		}
	}
}

func TestParseChunkID(t *testing.T) {
	digest := hex.EncodeToString(make([]byte, 32))
	v3Digest := "0123456789abcdef0000000000400000"

	tests := []struct {
		name       string
		id         string
		wantLayout ChunkLayout
		wantDigest string
		wantErr    bool
	}{
		{name: "legacy digest", id: digest, wantLayout: ChunkLayoutLegacy, wantDigest: digest},
		{name: "v1 digest", id: digest + chunkIDSuffixV1, wantLayout: ChunkLayoutV1, wantDigest: digest},
		{name: "v2 digest", id: digest + chunkIDSuffixV2, wantLayout: ChunkLayoutV2, wantDigest: digest},
		{name: "v3 digest", id: v3Digest + chunkIDSuffixV3, wantLayout: ChunkLayoutV3, wantDigest: v3Digest},
		{name: "v3 first collision probe", id: v3Digest + "-1" + chunkIDSuffixV3, wantLayout: ChunkLayoutV3, wantDigest: v3Digest},
		{name: "v3 last collision probe", id: fmt.Sprintf("%s-%d%s", v3Digest, maxChunkCollisionProbes, chunkIDSuffixV3), wantLayout: ChunkLayoutV3, wantDigest: v3Digest},
		{name: "v3 probe past limit", id: fmt.Sprintf("%s-%d%s", v3Digest, maxChunkCollisionProbes+1, chunkIDSuffixV3), wantErr: true},
		{name: "v3 probe zero", id: v3Digest + "-0" + chunkIDSuffixV3, wantErr: true},
		{name: "v3 probe leading zero", id: v3Digest + "-01" + chunkIDSuffixV3, wantErr: true},
		{name: "v3 probe empty", id: v3Digest + "-" + chunkIDSuffixV3, wantErr: true},
		{name: "v3 probe not decimal", id: v3Digest + "-1a" + chunkIDSuffixV3, wantErr: true},
		{name: "v3 probe negative", id: v3Digest + "--1" + chunkIDSuffixV3, wantErr: true},
		{name: "v3 with 64 hex digest", id: digest + chunkIDSuffixV3, wantErr: true},
		{name: "v3 short digest", id: v3Digest[2:] + chunkIDSuffixV3, wantErr: true},
		{name: "v3 shard suffix is not an id", id: v3Digest + chunkIDSuffixV3 + "_s1", wantErr: true},
		{name: "v2 with collision probe", id: digest + "-1" + chunkIDSuffixV2, wantErr: true},
		{name: "unknown suffix", id: digest + ".v9", wantErr: true},
		{name: "short", id: "abcd", wantErr: true},
		{name: "not hex", id: "zz" + digest[2:], wantErr: true},
		{name: "v3 not hex", id: "zz" + v3Digest[2:] + chunkIDSuffixV3, wantErr: true},
		{name: "path traversal", id: "../" + digest[3:], wantErr: true},
		{name: "v3 path traversal", id: "../" + v3Digest[3:] + chunkIDSuffixV3, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			layout, gotDigest, err := ParseChunkID(tc.id)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if layout != tc.wantLayout {
				t.Fatalf("layout=%v want %v", layout, tc.wantLayout)
			}
			if hex.EncodeToString(gotDigest) != tc.wantDigest {
				t.Fatalf("digest=%x want %s", gotDigest, tc.wantDigest)
			}
		})
	}
}

func TestValidateChunkKey(t *testing.T) {
	v3 := "0123456789abcdef0000000000400000" + chunkIDSuffixV3
	v3Probe := "0123456789abcdef0000000000400000-7" + chunkIDSuffixV3
	v2 := hex.EncodeToString(make([]byte, 32)) + chunkIDSuffixV2

	tests := []struct {
		name    string
		key     string
		wantErr bool
	}{
		{name: "v3 id", key: v3},
		{name: "v3 probe id", key: v3Probe},
		{name: "v3 shard", key: v3 + "_s0"},
		{name: "v3 probe shard", key: v3Probe + "_s12"},
		{name: "v2 shard", key: v2 + "_s3"},
		{name: "shard index too long", key: v3 + "_s1234", wantErr: true},
		{name: "empty shard index", key: v3 + "_s", wantErr: true},
		{name: "shard before probe", key: "0123456789abcdef0000000000400000_s1-7" + chunkIDSuffixV3, wantErr: true},
		{name: "probe after shard", key: v3 + "_s1-7", wantErr: true},
		{name: "double shard", key: v3 + "_s1_s2", wantErr: true},
		{name: "shard of another geometry", key: v3Probe + "_e4-2_s5"},
		{name: "geometry without parity", key: v3 + "_e4_s5", wantErr: true},
		{name: "geometry with a path", key: v3 + "_e4-../_s5", wantErr: true},
		{name: "geometry without shard", key: v3 + "_e4-2", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateChunkKey(tc.key)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if err == nil {
				if _, pathErr := localChunkPath(tc.key); pathErr != nil {
					t.Fatalf("localChunkPath: %v", pathErr)
				}
			}
		})
	}
}

func TestCollisionChunkID(t *testing.T) {
	base := "0123456789abcdef0000000000400000" + chunkIDSuffixV3

	tests := []struct {
		probe int
		want  string
	}{
		{probe: 0, want: base},
		{probe: 1, want: "0123456789abcdef0000000000400000-1" + chunkIDSuffixV3},
		{probe: maxChunkCollisionProbes, want: fmt.Sprintf("0123456789abcdef0000000000400000-%d%s", maxChunkCollisionProbes, chunkIDSuffixV3)},
	}

	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			got := collisionChunkID(base, tc.probe)
			if got != tc.want {
				t.Fatalf("collisionChunkID=%s want %s", got, tc.want)
			}
			if !IsValidChunkID(got) {
				t.Fatalf("%s is not a valid chunk id", got)
			}
		})
	}
}

func TestChunkWriteCollectsDirsToSync(t *testing.T) {
	tests := []struct {
		name     string
		prewrite bool
		wantDirs int
	}{
		{name: "new chunk in fresh fan-out dirs syncs leaf and created parents", wantDirs: 3},
		{name: "dedup hit still syncs the leaf dir", prewrite: true, wantDirs: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			sum := blake3.Sum256([]byte(tc.name))
			id := chunkID(ChunkLayoutV1, sum[:])
			payload := []byte("payload")

			if tc.prewrite {
				if err := (LocalChunkStore{}).PutRaw(id, payload); err != nil {
					t.Fatalf("prewrite: %v", err)
				}
			}

			dirs := dirSyncSet{}
			if err := putLocalChunk(id, payload, dirs); err != nil {
				t.Fatalf("putLocalChunk: %v", err)
			}
			if len(dirs) != tc.wantDirs {
				t.Fatalf("dirs to sync=%d want %d: %v", len(dirs), tc.wantDirs, dirs)
			}
			if err := dirs.sync(); err != nil {
				t.Fatalf("sync dirs: %v", err)
			}
		})
	}
}

func TestNewChunksUseV3ChecksumLayout(t *testing.T) {
	tests := []struct {
		name     string
		sealed   bool
		compress bool
	}{
		{name: "plain raw"},
		{name: "plain compressed", compress: true},
		{name: "sealed raw", sealed: true},
		{name: "sealed compressed", sealed: true, compress: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, tc.compress)

			data := chunkTestPayload(t, payloadCompressible, 1024)
			var enc *EncryptParams
			if tc.sealed {
				enc = testEncryptParams(t)
			}

			ids, _, _, err := ChunkAndHashOpts(bytes.NewReader(data), config.ChunksPath(), enc)
			if err != nil {
				t.Fatalf("ChunkAndHashOpts: %v", err)
			}
			UnpinChunks(ids)

			stored := readChunkFile(t, ids[0])
			if stored[chunkVersionOffset] != 3 {
				t.Fatalf("header version=%d want 3", stored[chunkVersionOffset])
			}

			digested := data
			if tc.sealed {
				digested = stored
			}
			want := fmt.Sprintf("%08x%08x%016x%s",
				crc32.Checksum(digested, crc32.MakeTable(crc32.Castagnoli)),
				crc32.ChecksumIEEE(digested),
				len(digested),
				chunkIDSuffixV3)
			if ids[0] != want {
				t.Fatalf("chunk id=%s want %s", ids[0], want)
			}
			if !VerifyStoredChunk(ids[0], stored) {
				t.Fatal("fresh v3 chunk failed verification")
			}
		})
	}
}

func TestChunkHeaderVersionMustMatchID(t *testing.T) {
	plain := []byte("version-pinned chunk body")
	v1Sum := blake3.Sum256(plain)
	v2Sum := sha256.Sum256(plain)
	v3Sum := ChunkLayoutV3.digest(plain)
	v3Corrupt := append([]byte(nil), plain...)
	v3Corrupt[0] ^= 1

	tests := []struct {
		name   string
		id     string
		stored []byte
		want   bool
	}{
		{name: "v1 header under v1 id", id: chunkID(ChunkLayoutV1, v1Sum[:]), stored: framed(ChunkLayoutV1, plain), want: true},
		{name: "v2 header under v2 id", id: chunkID(ChunkLayoutV2, v2Sum[:]), stored: framed(ChunkLayoutV2, plain), want: true},
		{name: "v3 header under v3 id", id: chunkID(ChunkLayoutV3, v3Sum), stored: framed(ChunkLayoutV3, plain), want: true},
		{name: "v3 header under v3 probe id", id: collisionChunkID(chunkID(ChunkLayoutV3, v3Sum), 2), stored: framed(ChunkLayoutV3, plain), want: true},
		{name: "v1 header under v2 id", id: chunkID(ChunkLayoutV2, v2Sum[:]), stored: framed(ChunkLayoutV1, plain)},
		{name: "v2 header under v1 id", id: chunkID(ChunkLayoutV1, v1Sum[:]), stored: framed(ChunkLayoutV2, plain)},
		{name: "v2 header under v3 id", id: chunkID(ChunkLayoutV3, v3Sum), stored: framed(ChunkLayoutV2, plain)},
		{name: "v3 header under v2 id", id: chunkID(ChunkLayoutV2, v2Sum[:]), stored: framed(ChunkLayoutV3, plain)},
		{name: "blake3 digest under v2 id", id: chunkID(ChunkLayoutV2, v1Sum[:]), stored: framed(ChunkLayoutV2, plain)},
		{name: "flipped bit under v3 id", id: chunkID(ChunkLayoutV3, v3Sum), stored: framed(ChunkLayoutV3, v3Corrupt)},
		{name: "truncated body under v3 id", id: chunkID(ChunkLayoutV3, v3Sum), stored: framed(ChunkLayoutV3, plain[:len(plain)-1])},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := VerifyStoredChunk(tc.id, tc.stored); got != tc.want {
				t.Fatalf("VerifyStoredChunk=%v want %v", got, tc.want)
			}
		})
	}
}

func framed(layout ChunkLayout, plain []byte) []byte {
	header := chunkHeader(layout, 0)
	return append(header[:], plain...)
}
