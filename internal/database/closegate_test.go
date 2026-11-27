package database

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/pebble"
)

type storeOp struct {
	name string
	run  func(db *PebbleDB, i int) error
}

func storeOps(checkpointDir string) []storeOp {
	key := func(i int) []byte { return []byte(fmt.Sprintf("k%04d", i%64)) }

	return []storeOp{
		{name: "get", run: func(db *PebbleDB, i int) error {
			_, err := db.Get(key(i))
			return err
		}},
		{name: "view", run: func(db *PebbleDB, i int) error {
			return db.View(key(i), func([]byte) error { return nil })
		}},
		{name: "put", run: func(db *PebbleDB, i int) error { return db.Put(key(i), []byte("v")) }},
		{name: "put silent", run: func(db *PebbleDB, i int) error { return db.PutSilent(key(i), []byte("v")) }},
		{name: "delete", run: func(db *PebbleDB, i int) error { return db.Delete(key(i)) }},
		{name: "delete silent", run: func(db *PebbleDB, i int) error { return db.DeleteSilent(key(i)) }},
		{name: "exist", run: func(db *PebbleDB, i int) error {
			_, err := db.Exist(key(i))
			return err
		}},
		{name: "delete batch", run: func(db *PebbleDB, i int) error { return db.DeleteBatch([][]byte{key(i)}) }},
		{name: "apply batch", run: func(db *PebbleDB, i int) error {
			return db.ApplyBatch([]BatchOp{{Key: key(i), Value: []byte("v")}})
		}},
		{name: "iterator", run: func(db *PebbleDB, i int) error {
			it, err := db.NewIteratorWithPrefix([]byte("k"))
			if err != nil {
				return err
			}
			for it.First(); it.Valid(); it.Next() {
				_ = it.Value()
			}
			return it.Close()
		}},
		{name: "snapshot iterator", run: func(db *PebbleDB, i int) error {
			snap, err := db.NewSnapshot()
			if err != nil {
				return err
			}
			defer snap.Close()

			it, err := snap.NewIteratorWithPrefix([]byte("k"))
			if err != nil {
				return err
			}
			for it.First(); it.Valid(); it.Next() {
				_ = it.Value()
			}
			return it.Close()
		}},
		{name: "checkpoint", run: func(db *PebbleDB, i int) error {
			return db.Checkpoint(filepath.Join(checkpointDir, fmt.Sprintf("cp-%d-%d", i, time.Now().UnixNano())))
		}},
	}
}

func TestPebbleDBOpsRaceClose(t *testing.T) {
	for _, op := range storeOps(t.TempDir()) {
		t.Run(op.name, func(t *testing.T) {
			db, err := NewPebbleDBWithSync(t.TempDir(), false)
			if err != nil {
				t.Fatalf("open: %v", err)
			}

			const workers = 8
			start := make(chan struct{})
			errs := make(chan error, workers)

			var wg sync.WaitGroup
			for w := range workers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					for i := 0; ; i++ {
						err := op.run(db, w*1000+i)
						if errors.Is(err, ErrClosed) {
							return
						}
						if err != nil && !errors.Is(err, pebble.ErrNotFound) {
							errs <- fmt.Errorf("%s: %w", op.name, err)
							return
						}
					}
				}()
			}

			close(start)
			time.Sleep(5 * time.Millisecond)
			if err := db.Close(); err != nil {
				t.Fatalf("close: %v", err)
			}

			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}

			if err := op.run(db, 0); !errors.Is(err, ErrClosed) {
				t.Fatalf("%s after close: err = %v, want ErrClosed", op.name, err)
			}
		})
	}
}

func TestPebbleDBCloseWaitsForOpenIterator(t *testing.T) {
	db, err := NewPebbleDBWithSync(t.TempDir(), false)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.Put([]byte("k1"), []byte("v")); err != nil {
		t.Fatalf("put: %v", err)
	}

	it, err := db.NewIteratorWithPrefix([]byte("k"))
	if err != nil {
		t.Fatalf("iterator: %v", err)
	}

	closed := make(chan error, 1)
	go func() { closed <- db.Close() }()

	select {
	case err := <-closed:
		t.Fatalf("close returned %v while an iterator was open", err)
	case <-time.After(20 * time.Millisecond):
	}

	if _, err := db.Get([]byte("k1")); !errors.Is(err, ErrClosed) {
		t.Fatalf("get while closing: err = %v, want ErrClosed", err)
	}

	if !it.First() || string(it.Key()) != "k1" {
		t.Fatalf("iterator unusable while close is pending")
	}
	if err := it.Close(); err != nil {
		t.Fatalf("iterator close: %v", err)
	}

	if err := <-closed; err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}
