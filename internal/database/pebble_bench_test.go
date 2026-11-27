package database

import (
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
