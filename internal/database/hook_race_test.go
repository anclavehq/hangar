package database

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

type countingHook struct {
	puts    atomic.Int64
	deletes atomic.Int64
}

func (h *countingHook) OnPut(key, value []byte) { h.puts.Add(1) }

func (h *countingHook) OnDelete(key []byte) { h.deletes.Add(1) }

func TestPebbleDBHookConcurrentSwap(t *testing.T) {
	tests := []struct {
		name  string
		write func(db *PebbleDB, i int) error
	}{
		{name: "put", write: func(db *PebbleDB, i int) error {
			return db.Put([]byte(fmt.Sprintf("k%d", i)), []byte("v"))
		}},
		{name: "delete", write: func(db *PebbleDB, i int) error {
			return db.Delete([]byte(fmt.Sprintf("k%d", i)))
		}},
		{name: "batch", write: func(db *PebbleDB, i int) error {
			return db.ApplyBatch([]BatchOp{{Key: []byte(fmt.Sprintf("k%d", i)), Value: []byte("v")}})
		}},
		{name: "delete batch", write: func(db *PebbleDB, i int) error {
			return db.DeleteBatch([][]byte{[]byte(fmt.Sprintf("k%d", i))})
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, err := NewPebbleDBWithSync(t.TempDir(), false)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { _ = db.Close() })

			hook := &countingHook{}
			const writes = 200

			var wg sync.WaitGroup
			wg.Add(2)

			go func() {
				defer wg.Done()
				for range writes {
					db.SetHook(hook)
					db.ClearHook()
				}
			}()

			errs := make(chan error, writes)
			go func() {
				defer wg.Done()
				for i := range writes {
					if err := tc.write(db, i); err != nil {
						errs <- err
					}
				}
			}()

			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatalf("write: %v", err)
			}

			db.SetHook(hook)
			before := hook.puts.Load() + hook.deletes.Load()
			if err := tc.write(db, writes); err != nil {
				t.Fatalf("final write: %v", err)
			}
			if after := hook.puts.Load() + hook.deletes.Load(); after != before+1 {
				t.Fatalf("hook calls = %d, want %d", after, before+1)
			}
		})
	}
}
