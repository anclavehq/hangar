package storage

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/zeebo/blake3"
)

func streamTestZstd(t *testing.T, plain []byte) []byte {
	t.Helper()

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	defer enc.Close()

	return enc.EncodeAll(plain, nil)
}

func streamTestFlipLastByte(data []byte) []byte {
	out := bytes.Clone(data)
	out[len(out)-1] ^= 0xFF
	return out
}

type streamVerifyCase struct {
	name   string
	id     string
	stored []byte
	want   bool
}

func framedStreamVerifyCases(t *testing.T, layout ChunkLayout, name string, plain []byte) []streamVerifyCase {
	t.Helper()

	id := chunkID(layout, layout.digest(plain))

	zstdHeader := chunkHeader(layout, chunkFlagZstd)
	plainHeader := chunkHeader(layout, 0)
	framedZstd := append(zstdHeader[:], streamTestZstd(t, plain)...)
	framedPlain := append(plainHeader[:], plain...)

	sealedHeader := chunkHeader(layout, chunkFlagSealed)
	sealed := append(sealedHeader[:], bytes.Repeat([]byte{0x5A}, 2048)...)
	sealedID := chunkID(layout, layout.digest(sealed))

	return []streamVerifyCase{
		{name: name + " plain", id: id, stored: framedPlain, want: true},
		{name: name + " plain corrupted", id: id, stored: streamTestFlipLastByte(framedPlain), want: false},
		{name: name + " zstd", id: id, stored: framedZstd, want: true},
		{name: name + " zstd corrupted", id: id, stored: streamTestFlipLastByte(framedZstd), want: false},
		{name: name + " sealed", id: sealedID, stored: sealed, want: true},
		{name: name + " sealed corrupted", id: sealedID, stored: streamTestFlipLastByte(sealed), want: false},
	}
}

func TestVerifyStoredChunkStreamMatchesWholeFileVerification(t *testing.T) {
	plain := bytes.Repeat([]byte("stream verification payload "), 4096)
	digest := blake3.Sum256(plain)
	legacyID := hex.EncodeToString(digest[:])

	tests := []streamVerifyCase{
		{name: "legacy plain", id: legacyID, stored: plain, want: true},
		{name: "legacy plain corrupted", id: legacyID, stored: streamTestFlipLastByte(plain), want: false},
		{name: "legacy zstd", id: legacyID, stored: streamTestZstd(t, plain), want: true},
		{name: "legacy zstd corrupted", id: legacyID, stored: streamTestFlipLastByte(streamTestZstd(t, plain)), want: false},
		{name: "invalid id", id: "not-a-chunk", stored: plain, want: false},
	}
	tests = append(tests, framedStreamVerifyCases(t, ChunkLayoutV1, "v1", plain)...)
	tests = append(tests, framedStreamVerifyCases(t, ChunkLayoutV2, "v2", plain)...)
	tests = append(tests, framedStreamVerifyCases(t, ChunkLayoutV3, "v3", plain)...)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := VerifyStoredChunkStream(tc.id, bytes.NewReader(tc.stored))
			if err != nil {
				t.Fatalf("VerifyStoredChunkStream: %v", err)
			}
			if got != tc.want {
				t.Fatalf("stream verify = %v, want %v", got, tc.want)
			}
			if whole := VerifyStoredChunk(tc.id, tc.stored); whole != got {
				t.Fatalf("stream verify = %v, whole-file verify = %v", got, whole)
			}
		})
	}
}

func TestVerifyStoredChunkStreamDefersUnknownHeaders(t *testing.T) {
	digest := blake3.Sum256([]byte("x"))
	unknownFlags := chunkHeader(ChunkLayoutV1, 0x80)

	tests := []struct {
		name   string
		stored []byte
	}{
		{name: "bad magic", stored: []byte("HGC\x09\x00payload")},
		{name: "unknown flags", stored: append(unknownFlags[:], 'x')},
		{name: "truncated header", stored: []byte("HG")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := VerifyStoredChunkStream(chunkID(ChunkLayoutV1, digest[:]), bytes.NewReader(tc.stored))
			if !errors.Is(err, ErrChunkNotStreamable) {
				t.Fatalf("err = %v, want ErrChunkNotStreamable", err)
			}
		})
	}
}
