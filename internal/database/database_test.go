package database

import (
	"errors"
	"sync"
	"testing"
)

var errStoreClosed = errors.New("store closed")

func readThroughLocalStore(key []byte) error {
	db := LocalStore()
	if db == nil {
		return errStoreClosed
	}
	_, err := db.Exist(key)
	return err
}

func TestCloseWhileReadersPollLocalStore(t *testing.T) {
	tests := []struct {
		name    string
		readers int
		closes  int
	}{
		{name: "single reader single close", readers: 1, closes: 1},
		{name: "many readers repeated close", readers: 16, closes: 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Init(t.TempDir(), false); err != nil {
				t.Fatalf("Init: %v", err)
			}
			t.Cleanup(func() { _ = Close() })

			start := make(chan struct{})
			var wg sync.WaitGroup

			for range tt.readers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					for range 200 {
						_ = LocalStore()
					}
				}()
			}

			for range tt.closes {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if err := Close(); err != nil {
						t.Errorf("Close: %v", err)
					}
				}()
			}

			close(start)
			wg.Wait()

			if db := LocalStore(); db != nil {
				t.Fatalf("LocalStore after Close = %p, want nil", db)
			}
			if err := readThroughLocalStore([]byte("k")); !errors.Is(err, errStoreClosed) {
				t.Fatalf("read after Close: err=%v, want errStoreClosed", err)
			}
			if err := Close(); err != nil {
				t.Fatalf("second Close: %v", err)
			}
		})
	}
}
