package gc

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"testing"

	"github.com/anclavehq/hangar/internal/config"

	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func BenchmarkRunGarbageCollectionMarkPhase(b *testing.B) {
	testutil.SetupDB(b)
	cfg := config.ServerConfig()
	prev := cfg.DataDirectory
	cfg.DataDirectory = b.TempDir()
	b.Cleanup(func() { cfg.DataDirectory = prev })
	if err := os.MkdirAll(config.ChunksPath(), 0755); err != nil {
		b.Fatal(err)
	}

	for i := 0; i < 20000; i++ {
		ids := make([]string, 8)
		for c := range ids {
			var digest [16]byte
			binary.BigEndian.PutUint64(digest[0:8], uint64(i*8+c)*0x9e3779b97f4a7c15)
			binary.BigEndian.PutUint64(digest[8:16], 4<<20)
			ids[c] = hex.EncodeToString(digest[:]) + ".v3"
		}
		if err := storage.StoreMetadataInBucket("bench", &storage.Metadatas{Key: fmt.Sprintf("obj-%06d", i), Size: 32 << 20, ChunkHashes: ids}); err != nil {
			b.Fatal(err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		if _, err := RunGarbageCollection(context.Background(), false); err != nil {
			b.Fatal(err)
		}
	}
}
