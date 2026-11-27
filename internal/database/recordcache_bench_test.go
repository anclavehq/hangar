package database

import (
	"fmt"
	"sync"
	"testing"
)

func BenchmarkRecordCacheGetUnderWrites(b *testing.B) {
	db, err := NewPebbleDBWithSync(b.TempDir(), false)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()

	cache := NewRecordCache[string]()
	key := []byte("bucket:hot")
	if err := db.Put(key, []byte(`{"name":"hot"}`)); err != nil {
		b.Fatal(err)
	}
	decode := func(raw []byte) (string, error) { return string(raw), nil }

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_ = db.Put([]byte(fmt.Sprintf("meta:hot/k%d", i%4096)), []byte("x"))
		}
	}()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := cache.Get(db, key, decode); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()

	close(stop)
	wg.Wait()
}
