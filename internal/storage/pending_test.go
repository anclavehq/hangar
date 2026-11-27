package storage

import (
	"sync"
	"testing"
)

func TestPinChunkCounts(t *testing.T) {
	tests := []struct {
		name       string
		pins       int
		unpins     int
		wantPinned bool
	}{
		{"never pinned", 0, 0, false},
		{"pinned once", 1, 0, true},
		{"pinned then unpinned", 1, 1, false},
		{"pinned three times unpinned twice", 3, 2, true},
		{"extra unpins do not underflow", 1, 3, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := "pin-count-" + tt.name

			for i := 0; i < tt.pins; i++ {
				PinChunk(h)
			}
			for i := 0; i < tt.unpins; i++ {
				UnpinChunks([]string{h})
			}
			t.Cleanup(func() {
				for IsChunkPinned(h) {
					UnpinChunks([]string{h})
				}
			})

			if got := IsChunkPinned(h); got != tt.wantPinned {
				t.Errorf("IsChunkPinned: got=%v want=%v", got, tt.wantPinned)
			}
		})
	}
}

func TestPinChunkIgnoresEmptyHash(t *testing.T) {
	PinChunks([]string{"", "pin-real"})
	defer UnpinChunks([]string{"", "pin-real"})

	if IsChunkPinned("") {
		t.Error("empty hash must never be pinned")
	}
	if !IsChunkPinned("pin-real") {
		t.Error("real hash should be pinned")
	}
}

func TestPinChunkConcurrentBalanced(t *testing.T) {
	const h = "pin-race"
	const goroutines = 20
	const iterations = 200

	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				PinChunk(h)
				UnpinChunks([]string{h})
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = IsChunkPinned(h)
			}
		}()
	}
	wg.Wait()

	if IsChunkPinned(h) {
		t.Fatal("pin count not zero after balanced pins")
	}
}

func TestRemoveChunkIfUnpinned(t *testing.T) {
	pin := func(h string) { PinChunk(h) }
	unpin := func(h string) { UnpinChunks([]string{h}) }
	noop := func(string) {}

	tests := []struct {
		name        string
		before      func(h string)
		during      func(h string)
		wantRemoved bool
	}{
		{"unpinned chunk is removed", noop, noop, true},
		{"chunk released before the sweep is removed", func(h string) { pin(h); unpin(h) }, noop, true},
		{"pinned chunk is kept", noop, pin, false},
		{"chunk pinned and released during the sweep is kept", noop, func(h string) { pin(h); unpin(h) }, false},
		{"chunk pinned before the sweep and released during it is kept", pin, unpin, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := "sweep-" + tt.name

			tt.before(h)
			BeginChunkSweep()
			tt.during(h)

			removed, err := RemoveChunkIfUnpinned(h, func() error { return nil })
			EndChunkSweep()
			for IsChunkPinned(h) {
				unpin(h)
			}

			if err != nil {
				t.Fatalf("RemoveChunkIfUnpinned: %v", err)
			}
			if removed != tt.wantRemoved {
				t.Errorf("removed: got=%v want=%v", removed, tt.wantRemoved)
			}
		})
	}
}

func TestEndChunkSweepForgetsTouchedChunks(t *testing.T) {
	const h = "sweep-forget"

	BeginChunkSweep()
	PinChunk(h)
	UnpinChunks([]string{h})
	EndChunkSweep()

	BeginChunkSweep()
	removed, err := RemoveChunkIfUnpinned(h, func() error { return nil })
	EndChunkSweep()

	if err != nil {
		t.Fatalf("RemoveChunkIfUnpinned: %v", err)
	}
	if !removed {
		t.Error("chunk touched in a previous sweep must be removable in the next one")
	}
}

func TestPinChunkWaitsForInFlightRemoval(t *testing.T) {
	const h = "sweep-inflight"

	var mu sync.Mutex
	var order []string
	record := func(event string) {
		mu.Lock()
		order = append(order, event)
		mu.Unlock()
	}

	started := make(chan struct{})
	release := make(chan struct{})
	pinned := make(chan struct{})

	go func() {
		<-started
		go func() {
			PinChunk(h)
			record("pinned")
			close(pinned)
		}()
		close(release)
	}()

	BeginChunkSweep()
	removed, err := RemoveChunkIfUnpinned(h, func() error {
		close(started)
		<-release
		record("removed")
		return nil
	})
	EndChunkSweep()

	<-pinned
	defer UnpinChunks([]string{h})

	if err != nil || !removed {
		t.Fatalf("RemoveChunkIfUnpinned: removed=%v err=%v", removed, err)
	}
	if len(order) != 2 || order[0] != "removed" {
		t.Errorf("pin completed before the removal holding its shard: %v", order)
	}
}
