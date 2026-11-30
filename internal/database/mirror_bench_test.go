package database

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/phuslu/log"
)

type benchDrives struct {
	roots []string
}

func (d benchDrives) SetID() string               { return "bench" }
func (d benchDrives) DriveCount() int             { return len(d.roots) }
func (d benchDrives) DriveRoot(i int) string      { return d.roots[i] }
func (d benchDrives) DriveID(i int) string        { return fmt.Sprintf("drive-%d", i) }
func (d benchDrives) DriveWritable(int) bool      { return true }
func (d benchDrives) ReportDriveError(int, error) {}

func openBenchStore(b *testing.B, copies int, syncWrites bool) *PebbleDB {
	b.Helper()

	level := log.DefaultLogger.Level
	log.DefaultLogger.Level = log.ErrorLevel
	b.Cleanup(func() { log.DefaultLogger.Level = level })

	if copies == 1 {
		db, err := NewPebbleDBWithSync(filepath.Join(b.TempDir(), "store"), syncWrites)
		if err != nil {
			b.Fatal(err)
		}
		return db
	}

	roots := make([]string, copies)
	for i := range roots {
		roots[i] = filepath.Join(b.TempDir(), fmt.Sprintf("d%d", i))
		if err := os.MkdirAll(roots[i], 0o755); err != nil {
			b.Fatal(err)
		}
	}
	db, err := openMirror(context.Background(), MirrorOptions{Drives: benchDrives{roots: roots}, Copies: copies, SyncWrites: syncWrites})
	if err != nil {
		b.Fatal(err)
	}
	return db
}

// BenchmarkMetadataCommit measures the metadata commit of a small object PUT: the object record,
// its version entry and the bucket usage counter in one batch. All copies share one SSD here, so
// the mirror numbers are a lower bound of its overhead on separate drives.
func BenchmarkMetadataCommit(b *testing.B) {
	record := bytes.Repeat([]byte{'m'}, 320)
	version := bytes.Repeat([]byte{'v'}, 48)
	usage := bytes.Repeat([]byte{'u'}, 16)

	for _, syncWrites := range []bool{true, false} {
		for _, copies := range []int{1, 2, 3} {
			for _, mode := range []string{"serial", "parallel"} {
				name := fmt.Sprintf("sync=%v/copies=%d/%s", syncWrites, copies, mode)
				b.Run(name, func(b *testing.B) {
					db := openBenchStore(b, copies, syncWrites)
					defer db.Close()

					var n atomic.Int64
					commit := func() {
						i := n.Add(1)
						key := fmt.Appendf(nil, "metadata:bench/obj-%012d", i)
						ops := []BatchOp{
							{Key: key, Value: record},
							{Key: append([]byte("version:"), key...), Value: version},
							{Key: []byte("usage:bench"), Value: usage},
						}
						if err := db.ApplyBatch(ops); err != nil {
							b.Fatal(err)
						}
					}

					b.ReportAllocs()
					b.ResetTimer()
					if mode == "serial" {
						for b.Loop() {
							commit()
						}
						return
					}
					b.SetParallelism(8)
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							commit()
						}
					})
				})
			}
		}
	}
}
