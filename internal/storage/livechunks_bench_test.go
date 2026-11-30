package storage

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

const (
	benchV3Records        = 20000
	benchV3ChunksPerEntry = 8
)

func benchV3ChunkID(n int) string {
	var digest [chunkChecksumLen]byte
	binary.BigEndian.PutUint64(digest[0:8], uint64(n)*0x9e3779b97f4a7c15)
	binary.BigEndian.PutUint64(digest[8:16], 4<<20)
	return hex.EncodeToString(digest[:]) + chunkIDSuffixV3
}

func benchV3Metadata(record int) *Metadatas {
	m := benchMetadata()
	m.Key = fmt.Sprintf("obj-%06d", record)
	m.ChunkHashes = make([]string, benchV3ChunksPerEntry)
	for i := range m.ChunkHashes {
		m.ChunkHashes[i] = benchV3ChunkID(record*benchV3ChunksPerEntry + i)
	}
	return m
}

func BenchmarkEncodeMetadataV3Chunks(b *testing.B) {
	m := benchV3Metadata(1)
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_ = encodeMetadata(m)
	}
}

func BenchmarkDecodeMetadataV3Chunks(b *testing.B) {
	raw := encodeMetadata(benchV3Metadata(1))
	b.ReportMetric(float64(len(raw)), "record-bytes")
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		if _, err := DecodeMetadata(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBuildLiveChunkSetV3(b *testing.B) {
	testutil.SetupDB(b)

	for i := 0; i < benchV3Records; i++ {
		if err := StoreMetadataInBucket("bench", benchV3Metadata(i)); err != nil {
			b.Fatal(err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		if _, err := BuildLiveChunkSet(); err != nil {
			b.Fatal(err)
		}
	}
}
