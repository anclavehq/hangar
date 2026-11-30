package database

import (
	"bytes"
	"fmt"
	"testing"
)

const benchKeyCount = 1024

func openBenchDB(b *testing.B) *PebbleDB {
	b.Helper()

	db, err := NewPebbleDBWithSync(b.TempDir(), false)
	if err != nil {
		b.Fatalf("open: %v", err)
	}
	b.Cleanup(func() { _ = db.Close() })

	return db
}

func benchKeys() [][]byte {
	keys := make([][]byte, benchKeyCount)
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("bench:%06d", i))
	}
	return keys
}

func BenchmarkPebbleGet(b *testing.B) {
	db := openBenchDB(b)
	keys := benchKeys()
	for _, k := range keys {
		if err := db.Put(k, []byte("value")); err != nil {
			b.Fatalf("seed: %v", err)
		}
	}

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if _, err := db.Get(keys[i%benchKeyCount]); err != nil {
				b.Errorf("get: %v", err)
				return
			}
			i++
		}
	})
}

func BenchmarkPebblePut(b *testing.B) {
	db := openBenchDB(b)
	keys := benchKeys()
	value := []byte("value")

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if err := db.Put(keys[i%benchKeyCount], value); err != nil {
				b.Errorf("put: %v", err)
				return
			}
			i++
		}
	})
}

const (
	flushedKeyCount   = 100_000
	flushedValueBytes = 256
	flushedScanPage   = 1000
)

func openFlushedBenchDB(b *testing.B) (*PebbleDB, [][]byte) {
	b.Helper()

	db := openBenchDB(b)
	value := bytes.Repeat([]byte("v"), flushedValueBytes)
	keys := make([][]byte, flushedKeyCount)

	batch := make([]BatchOp, 0, flushedScanPage)
	for i := range keys {
		keys[i] = []byte(fmt.Sprintf("bucket/obj-%08d", i))
		batch = append(batch, BatchOp{Key: keys[i], Value: value})
		if len(batch) == cap(batch) {
			if err := db.ApplyBatch(batch); err != nil {
				b.Fatalf("seed: %v", err)
			}
			batch = batch[:0]
		}
	}

	if err := db.primary.Load().db.Flush(); err != nil {
		b.Fatalf("flush: %v", err)
	}
	if err := db.primary.Load().db.Compact([]byte("bucket/"), []byte("bucket0"), true); err != nil {
		b.Fatalf("compact: %v", err)
	}

	return db, keys
}

func BenchmarkPebbleGetFlushed(b *testing.B) {
	db, keys := openFlushedBenchDB(b)

	b.ReportAllocs()
	b.ResetTimer()

	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			if _, err := db.Get(keys[(i*7919)%flushedKeyCount]); err != nil {
				b.Errorf("get: %v", err)
				return
			}
			i++
		}
	})
}

func BenchmarkPebbleScanFlushed(b *testing.B) {
	db, keys := openFlushedBenchDB(b)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		snap, err := db.NewSnapshot()
		if err != nil {
			b.Fatalf("snapshot: %v", err)
		}

		it, err := snap.NewIteratorWithPrefix([]byte("bucket/"))
		if err != nil {
			b.Fatalf("iterator: %v", err)
		}

		start := keys[(i*flushedScanPage)%flushedKeyCount]
		seen := 0
		for ok := it.SeekGE(start); ok && seen < flushedScanPage; ok = it.Next() {
			seen++
		}

		if err := it.Close(); err != nil {
			b.Fatalf("close iterator: %v", err)
		}
		if err := snap.Close(); err != nil {
			b.Fatalf("close snapshot: %v", err)
		}
	}
}
