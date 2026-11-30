package storage

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

const benchLiveRecords = 10000

func benchMetadata() *Metadatas {
	hashes := make([]string, 16)
	for i := range hashes {
		hashes[i] = liveTestHash(fmt.Sprintf("chunk-%d", i))
	}

	return &Metadatas{
		Key:               "photos/2026/11/27/holiday-picture-0001.jpg",
		ETag:              "\"9b2cf535f27731c974343645a3985328-16\"",
		Size:              67108864,
		ContentType:       "image/jpeg",
		CreatedAt:         1764240000123,
		ObjectHash:        liveTestHash("object"),
		ChunkHashes:       hashes,
		VersionID:         "01JDQ8X3V9K2M7N4P5R6S8T0W1",
		PartSizes:         []int64{8388608, 8388608, 8388608, 8388608, 8388608, 8388608, 8388608, 8388608},
		ChunkSize:         4194304,
		ChecksumAlgorithm: "CRC32C",
		ChecksumValue:     "yZRlqg==-8",
		Tags:              []Tag{{Key: "project", Value: "hangar"}, {Key: "env", Value: "prod"}},
		ObjectHeaders: ObjectHeaders{
			CacheControl: "max-age=3600",
			UserMetadata: map[string]string{"owner": "mathis", "camera": "x100v", "location": "paris"},
		},
	}
}

func BenchmarkMetadataEncodeJSON(b *testing.B) {
	m := benchMetadata()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		if _, err := json.Marshal(m); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMetadataDecodeJSON(b *testing.B) {
	raw, err := json.Marshal(benchMetadata())
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		var m Metadatas
		if err := json.Unmarshal(raw, &m); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMetadataEncodeBinary(b *testing.B) {
	m := benchMetadata()
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		_ = encodeMetadata(m)
	}
}

func BenchmarkMetadataDecodeBinary(b *testing.B) {
	raw := encodeMetadata(benchMetadata())
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		if _, err := DecodeMetadata(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkListEntryDecode(b *testing.B) {
	formats := []struct {
		name string
		raw  func() ([]byte, error)
	}{
		{"json", func() ([]byte, error) { return json.Marshal(benchMetadata()) }},
		{"binary", func() ([]byte, error) { return encodeMetadata(benchMetadata()), nil }},
	}

	for _, f := range formats {
		b.Run(f.name, func(b *testing.B) {
			raw, err := f.raw()
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()

			for i := 0; i < b.N; i++ {
				if _, err := DecodeListEntry(raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkBuildLiveChunkSet(b *testing.B) {
	testutil.SetupDB(b)

	m := benchMetadata()
	for i := 0; i < benchLiveRecords; i++ {
		m.Key = fmt.Sprintf("obj-%06d", i)
		m.ChunkHashes[0] = liveTestHash(m.Key)
		if err := StoreMetadataInBucket("bench", m); err != nil {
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
