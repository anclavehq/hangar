package storage

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/diskspace"
)

const benchChunkSize = 4 << 20

func setupStorageBench(b *testing.B, drives int) {
	b.Helper()

	tmp := b.TempDir()
	storageTable := fmt.Sprintf("chunk_size = %d\nenable_compression = false\nsync_writes = false\n", benchChunkSize)
	if drives > 1 {
		quoted := make([]string, drives)
		for i := range quoted {
			quoted[i] = fmt.Sprintf("%q", filepath.Join(tmp, fmt.Sprintf("drive%d", i)))
		}
		storageTable += fmt.Sprintf("drives = [%s]\n", strings.Join(quoted, ", "))
	}

	cfgPath := filepath.Join(tmp, "config.toml")
	contents := fmt.Sprintf("data_directory = %q\n\n[api]\nbind_addr = \":0\"\n\n[storage]\n%s", filepath.Join(tmp, "data"), storageTable)
	if err := os.WriteFile(cfgPath, []byte(contents), 0o644); err != nil {
		b.Fatalf("write config: %v", err)
	}
	if err := config.LoadServerConfig(cfgPath); err != nil {
		b.Fatalf("LoadServerConfig: %v", err)
	}
	if _, err := OpenChunkBackend(); err != nil {
		b.Fatalf("OpenChunkBackend: %v", err)
	}
	b.Cleanup(func() {
		SetChunkStore(nil)
		SetChunkBackend(nil)
		diskspace.ConfigureDrives(nil, 0, 0)
		_ = database.Close()
	})
}

func uniqueBody(body []byte, round uint64) {
	for off := 0; off < len(body); off += benchChunkSize {
		binary.LittleEndian.PutUint64(body[off:], round)
	}
}

var benchLayouts = []struct {
	name   string
	drives int
}{
	{name: "single", drives: 0},
	{name: "drives4", drives: 4},
}

var benchSizes = []int{1 << 20, 64 << 20}

func BenchmarkStoragePut(b *testing.B) {
	for _, layout := range benchLayouts {
		for _, size := range benchSizes {
			b.Run(fmt.Sprintf("%s/%dMiB", layout.name, size>>20), func(b *testing.B) {
				setupStorageBench(b, layout.drives)
				body := make([]byte, size)
				_, _ = rand.Read(body)

				b.SetBytes(int64(size))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					uniqueBody(body, uint64(i))
					ids, _, err := ChunkObject(bytes.NewReader(body), nil)
					if err != nil {
						b.Fatalf("ChunkObject: %v", err)
					}
					UnpinChunks(ids)

					b.StopTimer()
					for _, id := range ids {
						if err := ActiveChunkBackend().Delete(id); err != nil {
							b.Fatalf("Delete: %v", err)
						}
					}
					b.StartTimer()
				}
			})
		}
	}
}

func BenchmarkStorageGet(b *testing.B) {
	for _, layout := range benchLayouts {
		for _, size := range benchSizes {
			b.Run(fmt.Sprintf("%s/%dMiB", layout.name, size>>20), func(b *testing.B) {
				setupStorageBench(b, layout.drives)
				body := make([]byte, size)
				_, _ = rand.Read(body)

				ids, _, err := ChunkObject(bytes.NewReader(body), nil)
				if err != nil {
					b.Fatalf("ChunkObject: %v", err)
				}
				defer UnpinChunks(ids)

				b.SetBytes(int64(size))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					for _, id := range ids {
						rc, err := OpenChunk(id)
						if err != nil {
							b.Fatalf("OpenChunk: %v", err)
						}
						if _, err := io.Copy(io.Discard, rc); err != nil {
							b.Fatalf("read: %v", err)
						}
						rc.Close()
					}
				}
			})
		}
	}
}
