package storage

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/sowahq/hangar/internal/config"
)

func BenchmarkChunkObjectNewChunksNoSync(b *testing.B) {
	setupBenchDB(b)
	setupChunkerBench(b, false)

	cfg := config.ServerConfig()
	syncWrites := false
	cfg.Storage.SyncWrites = &syncWrites

	const chunks = 16
	body := make([]byte, chunks*config.ChunkSize())

	b.SetBytes(int64(len(body)))
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		for c := 0; c < chunks; c++ {
			binary.LittleEndian.PutUint64(body[c*config.ChunkSize():], uint64(i*chunks+c))
		}

		ids, _, err := ChunkObject(bytes.NewReader(body), nil)
		if err != nil {
			b.Fatal(err)
		}
		UnpinChunks(ids)
	}
}
