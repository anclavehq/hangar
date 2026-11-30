package object

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
)

const benchChunkSize = 4 << 20

var benchPutSizes = []struct {
	name string
	size int
}{
	{"4KiB", 4 << 10},
	{"1MiB", 1 << 20},
	{"64MiB", 64 << 20},
}

func setupBenchServer(b *testing.B) {
	b.Helper()

	tmp := b.TempDir()
	cfg := filepath.Join(tmp, "config.toml")
	contents := fmt.Sprintf(`data_directory = %q

[api]
bind_addr = ":0"

[storage]
chunk_size = %d
enable_compression = true

[garbage_collection]
interval_hours = 24
`, tmp, benchChunkSize)

	if err := os.WriteFile(cfg, []byte(contents), 0o644); err != nil {
		b.Fatalf("write config: %v", err)
	}
	if err := config.LoadServerConfig(cfg); err != nil {
		b.Fatalf("LoadServerConfig: %v", err)
	}
	if err := os.MkdirAll(config.ChunksPath(), 0o755); err != nil {
		b.Fatalf("MkdirAll chunks: %v", err)
	}
	if err := database.Init(filepath.Join(tmp, "store"), true); err != nil {
		b.Fatalf("database.Init: %v", err)
	}

	b.Cleanup(func() {
		if db := database.LocalStore(); db != nil {
			_ = db.Close()
		}
	})
}

func uniqueBenchBody(template []byte, seq uint64) []byte {
	body := append([]byte(nil), template...)
	for off := 0; off < len(body); off += benchChunkSize {
		binary.LittleEndian.PutUint64(body[off:], seq)
	}
	return body
}

func randomBenchTemplate(b *testing.B, size int) []byte {
	b.Helper()

	template := make([]byte, size)
	if _, err := rand.Read(template); err != nil {
		b.Fatalf("rand: %v", err)
	}
	return template
}

func BenchmarkPutObject(b *testing.B) {
	for _, tc := range benchPutSizes {
		b.Run(tc.name, func(b *testing.B) {
			setupBenchServer(b)
			template := randomBenchTemplate(b, tc.size)

			b.SetBytes(int64(tc.size))
			b.ResetTimer()

			for i := 0; i < b.N; i++ {
				b.StopTimer()
				body := uniqueBenchBody(template, uint64(i))
				b.StartTimer()

				_, err := PutObject(&PutObjectRequest{
					Bucket:        "bench",
					Key:           fmt.Sprintf("obj-%d", i),
					Body:          bytes.NewReader(body),
					ContentLength: int64(len(body)),
					ContentType:   "application/octet-stream",
				})
				if err != nil {
					b.Fatalf("PutObject: %v", err)
				}
			}
		})
	}
}

func BenchmarkPutObjectParallel(b *testing.B) {
	for _, tc := range benchPutSizes {
		b.Run(tc.name, func(b *testing.B) {
			setupBenchServer(b)
			template := randomBenchTemplate(b, tc.size)

			var seq atomic.Uint64

			b.SetBytes(int64(tc.size))
			b.SetParallelism(4)
			b.ResetTimer()

			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					n := seq.Add(1)
					body := uniqueBenchBody(template, n)

					_, err := PutObject(&PutObjectRequest{
						Bucket:        "bench",
						Key:           fmt.Sprintf("obj-%d", n),
						Body:          bytes.NewReader(body),
						ContentLength: int64(len(body)),
						ContentType:   "application/octet-stream",
					})
					if err != nil {
						b.Errorf("PutObject: %v", err)
						return
					}
				}
			})
		})
	}
}

func BenchmarkPutObjectDeferredHash(b *testing.B) {
	for _, tc := range benchPutSizes {
		b.Run(tc.name, func(b *testing.B) {
			setupBenchServer(b)
			template := randomBenchTemplate(b, tc.size)

			b.SetBytes(int64(tc.size))
			b.ResetTimer()

			for i := 0; i < b.N; i++ {
				b.StopTimer()
				body := uniqueBenchBody(template, uint64(i))
				b.StartTimer()

				_, err := PutObject(&PutObjectRequest{
					Bucket:          "bench",
					Key:             fmt.Sprintf("obj-%d", i),
					Body:            bytes.NewReader(body),
					ContentLength:   int64(len(body)),
					ContentType:     "application/octet-stream",
					DeferObjectHash: true,
				})
				if err != nil {
					b.Fatalf("PutObject: %v", err)
				}
			}
		})
	}
}
