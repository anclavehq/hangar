package object

import (
	"testing"

	"github.com/anclavehq/hangar/internal/storage"
)

const mib = 1 << 20

func chunkHashes(n int) []string {
	return make([]string, n)
}

func TestLocateChunk(t *testing.T) {
	cases := []struct {
		name      string
		meta      *storage.Metadatas
		offset    int64
		chunkSize int64
		want      ChunkPosition
	}{
		{
			name:      "single part regular layout",
			meta:      &storage.Metadatas{Size: 10 * mib, ChunkHashes: chunkHashes(3)},
			offset:    9 * mib,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 2, Offset: 1 * mib},
		},
		{
			name:      "stored chunk size wins over configured chunk size",
			meta:      &storage.Metadatas{Size: 10 * mib, PartSizes: []int64{5 * mib, 5 * mib}, ChunkSize: 1 * mib, ChunkHashes: chunkHashes(10)},
			offset:    6*mib + mib/2,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 6, Offset: mib / 2},
		},
		{
			name:      "single chunk object",
			meta:      &storage.Metadatas{Size: 100, ChunkHashes: chunkHashes(1)},
			offset:    42,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 0, Offset: 42},
		},
		{
			name:      "rclone 5MiB parts with 4MiB chunks second part",
			meta:      &storage.Metadatas{Size: 10 * mib, PartSizes: []int64{5 * mib, 5 * mib}, ChunkHashes: chunkHashes(4)},
			offset:    5*mib + 10,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 2, Offset: 10},
		},
		{
			name:      "rclone 5MiB parts short tail chunk of first part",
			meta:      &storage.Metadatas{Size: 10 * mib, PartSizes: []int64{5 * mib, 5 * mib}, ChunkHashes: chunkHashes(4)},
			offset:    4*mib + 7,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 1, Offset: 7},
		},
		{
			name:      "rclone 5MiB parts last chunk",
			meta:      &storage.Metadatas{Size: 10 * mib, PartSizes: []int64{5 * mib, 5 * mib}, ChunkHashes: chunkHashes(4)},
			offset:    9*mib + 3,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 3, Offset: 3},
		},
		{
			name:      "chunk size changed since upload derived from layout",
			meta:      &storage.Metadatas{Size: 7, ChunkHashes: chunkHashes(4)},
			offset:    5,
			chunkSize: 4,
			want:      ChunkPosition{Index: 2, Offset: 1},
		},
		{
			name:      "ambiguous chunk size after config change falls back to object start",
			meta:      &storage.Metadatas{Size: 10 * mib, ChunkHashes: chunkHashes(3)},
			offset:    6 * mib,
			chunkSize: 1 * mib,
			want:      ChunkPosition{Index: 0, Offset: 6 * mib},
		},
		{
			name: "sse per part counts used when present",
			meta: &storage.Metadatas{
				Size:               6 * mib,
				PartSizes:          []int64{5 * mib, 1 * mib},
				SSEPartChunkCounts: []int{2, 1},
				ChunkHashes:        chunkHashes(3),
			},
			offset:    5*mib + 1,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 2, Offset: 1},
		},
		{
			name:      "multipart counts inconsistent with chunk size falls back to object start",
			meta:      &storage.Metadatas{Size: 10 * mib, PartSizes: []int64{5 * mib, 5 * mib}, ChunkHashes: chunkHashes(4)},
			offset:    6 * mib,
			chunkSize: 1 * mib,
			want:      ChunkPosition{Index: 0, Offset: 6 * mib},
		},
		{
			name:      "copied multipart object without part sizes falls back to object start",
			meta:      &storage.Metadatas{Size: 10 * mib, ChunkHashes: chunkHashes(4)},
			offset:    6 * mib,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 0, Offset: 6 * mib},
		},
		{
			name:      "part sizes not matching object size falls back to object start",
			meta:      &storage.Metadatas{Size: 9 * mib, PartSizes: []int64{5 * mib, 5 * mib}, ChunkHashes: chunkHashes(4)},
			offset:    6 * mib,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 0, Offset: 6 * mib},
		},
		{
			name:      "empty part skipped",
			meta:      &storage.Metadatas{Size: 2 * mib, PartSizes: []int64{1 * mib, 0, 1 * mib}, ChunkHashes: chunkHashes(2)},
			offset:    1*mib + 5,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 1, Offset: 5},
		},
		{
			name:      "offset zero",
			meta:      &storage.Metadatas{Size: 10 * mib, PartSizes: []int64{5 * mib, 5 * mib}, ChunkHashes: chunkHashes(4)},
			offset:    0,
			chunkSize: 4 * mib,
			want:      ChunkPosition{Index: 0, Offset: 0},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := LocateChunk(tc.meta, tc.offset, tc.chunkSize)
			if got != tc.want {
				t.Fatalf("LocateChunk(offset=%d) = %+v, want %+v", tc.offset, got, tc.want)
			}
		})
	}
}
