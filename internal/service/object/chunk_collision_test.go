package object

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"testing"

	"github.com/zeebo/blake3"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/scrub"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func putTestObject(t *testing.T, bucketName, key string, body []byte) {
	t.Helper()

	req := &PutObjectRequest{Bucket: bucketName, Key: key, Body: bytes.NewReader(body), ContentType: "application/octet-stream"}
	if _, err := PutObject(req); err != nil {
		t.Fatalf("PutObject %s: %v", key, err)
	}
}

func getTestObject(t *testing.T, bucketName, key string) []byte {
	t.Helper()

	got, err := GetObject(&GetObjectRequest{Bucket: bucketName, Key: key})
	if err != nil {
		t.Fatalf("GetObject %s: %v", key, err)
	}
	body, err := io.ReadAll(got.Reader)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return body
}

func objectChunks(t *testing.T, bucketName, key string) []string {
	t.Helper()

	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if err != nil {
		t.Fatalf("metadata %s: %v", key, err)
	}
	return m.ChunkHashes
}

func assertScrubClean(t *testing.T) {
	t.Helper()

	stats, err := scrub.Run(scrub.Opts{DryRun: true})
	if err != nil {
		t.Fatalf("scrub: %v", err)
	}
	if stats.Corrupted != 0 || stats.MissingFiles != 0 || stats.DanglingRefs != 0 {
		t.Fatalf("scrub stats %+v, want clean", stats)
	}
}

func TestCollidingObjectsReadBackAndCollectIndependently(t *testing.T) {
	tests := []struct {
		name     string
		compress bool
		delete   string
		keep     string
	}{
		{name: "raw delete original", delete: "original", keep: "twin"},
		{name: "raw delete twin", delete: "twin", keep: "original"},
		{name: "compressed delete original", compress: true, delete: "original", keep: "twin"},
		{name: "compressed delete twin", compress: true, delete: "twin", keep: "original"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "collide")
			config.SetCompressionForTest(tc.compress)

			chunkSize := config.ChunkSize()
			const collidingChunk = 5

			original := randBytes(t, storage.InlineMaxBytes+8*chunkSize)
			twin := bytes.Clone(original)
			target := original[collidingChunk*chunkSize : (collidingChunk+1)*chunkSize]
			copy(twin[collidingChunk*chunkSize:], testutil.CollidingChunk(t, target))

			bodies := map[string][]byte{"original": original, "twin": twin}
			putTestObject(t, "collide", "original", original)
			putTestObject(t, "collide", "twin", twin)

			originalChunks := objectChunks(t, "collide", "original")
			twinChunks := objectChunks(t, "collide", "twin")
			for i := range originalChunks {
				same := originalChunks[i] == twinChunks[i]
				if i == collidingChunk && same {
					t.Fatalf("colliding chunk %d shared id %s", i, originalChunks[i])
				}
				if i != collidingChunk && !same {
					t.Fatalf("identical chunk %d not deduplicated: %s vs %s", i, originalChunks[i], twinChunks[i])
				}
			}

			for key, want := range bodies {
				if !bytes.Equal(getTestObject(t, "collide", key), want) {
					t.Fatalf("%s reads back wrong content", key)
				}
			}
			assertScrubClean(t)

			if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "collide", Key: tc.delete}); err != nil {
				t.Fatalf("DeleteObject: %v", err)
			}
			collectGarbage(t)

			deleted := map[string][]string{"original": originalChunks, "twin": twinChunks}[tc.delete]
			kept := objectChunks(t, "collide", tc.keep)
			if chunkFileExists(t, deleted[collidingChunk]) {
				t.Fatalf("orphan colliding chunk %s survived gc", deleted[collidingChunk])
			}
			for _, id := range kept {
				if !chunkFileExists(t, id) {
					t.Fatalf("live chunk %s collected", id)
				}
			}
			if !bytes.Equal(getTestObject(t, "collide", tc.keep), bodies[tc.keep]) {
				t.Fatalf("%s reads back wrong content after gc", tc.keep)
			}
			assertScrubClean(t)
		})
	}
}

func commitMixedLayoutObject(t *testing.T, bucketName, key string, compressed bool) []byte {
	t.Helper()

	chunkSize := config.ChunkSize()
	chunk := func(seed string) []byte {
		return bytes.Repeat([]byte(seed), chunkSize/len(seed)+1)[:chunkSize]
	}
	legacyPlain, v1Plain, v2Plain, v3Plain := chunk("legacy chunk "), chunk("v1 framed chunk "), chunk("v2 sha256 chunk "), chunk("v3 checksum chunk ")

	var flags byte
	if compressed {
		flags = v1FlagZstd
	}
	encode := func(plain []byte) []byte {
		if compressed {
			return legacyCompress(t, plain)
		}
		return plain
	}

	legacySum := blake3.Sum256(legacyPlain)
	legacyID := hex.EncodeToString(legacySum[:])
	writeLegacyChunkFile(t, legacyID, encode(legacyPlain))

	v1Sum := blake3.Sum256(v1Plain)
	v1ID := hex.EncodeToString(v1Sum[:]) + ".v1"
	v1Body := encode(v1Plain)
	writeLegacyChunkFile(t, v1ID, append(v1Header(flags), v1Body...))

	v2Sum := sha256.Sum256(v2Plain)
	v2ID := hex.EncodeToString(v2Sum[:]) + ".v2"
	v2Body := encode(v2Plain)
	writeLegacyChunkFile(t, v2ID, append([]byte{'H', 'G', 'C', 2, flags}, v2Body...))

	v3IDs, _, err := storage.ChunkObject(bytes.NewReader(v3Plain), nil)
	if err != nil {
		t.Fatalf("ChunkObject: %v", err)
	}
	defer storage.UnpinChunks(v3IDs)

	all := bytes.Join([][]byte{legacyPlain, v1Plain, v2Plain, v3Plain}, nil)
	m := &storage.Metadatas{
		Key:         key,
		ETag:        `"mixed"`,
		ContentType: "application/octet-stream",
		CreatedAt:   nowMillis(),
		Size:        int64(len(all)),
		ChunkHashes: append([]string{legacyID, v1ID, v2ID}, v3IDs...),
	}
	if err := storage.CommitObject(storage.ObjectCommit{Bucket: bucketName, Current: m}); err != nil {
		t.Fatalf("commit mixed object: %v", err)
	}
	return all
}

func TestMixedChunkLayoutsReadAndScrubClean(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		t.Run(map[bool]string{false: "raw", true: "compressed"}[compressed], func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "mixed")
			config.SetCompressionForTest(compressed)

			want := commitMixedLayoutObject(t, "mixed", "obj", compressed)

			chunks := objectChunks(t, "mixed", "obj")
			layouts := map[storage.ChunkLayout]bool{}
			for _, id := range chunks {
				layout, _, err := storage.ParseChunkID(id)
				if err != nil {
					t.Fatalf("parse %s: %v", id, err)
				}
				layouts[layout] = true
			}
			if len(layouts) != 4 {
				t.Fatalf("object spans layouts %v, want all four", layouts)
			}

			if !bytes.Equal(getTestObject(t, "mixed", "obj"), want) {
				t.Fatal("mixed layout object reads back wrong content")
			}

			chunkSize := int64(config.ChunkSize())
			start := chunkSize - 100
			if r := readRange(t, "mixed", "obj", nil, start, 3*chunkSize); !bytes.Equal(r, want[start:start+3*chunkSize]) {
				t.Fatal("range read across layouts mismatch")
			}

			assertScrubClean(t)
		})
	}
}
