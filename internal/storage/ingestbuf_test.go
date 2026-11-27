package storage

import (
	"bytes"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/testutil"
)

func TestIngestSlotCount(t *testing.T) {
	const chunkSize = 4 << 20

	tests := []struct {
		name        string
		memoryLimit int64
		chunkSize   int
		want        int
	}{
		{name: "no memory limit", memoryLimit: math.MaxInt64, chunkSize: chunkSize, want: unlimitedIngestBudget / chunkSize},
		{name: "2 GiB container soft limit", memoryLimit: 1536 << 20, chunkSize: chunkSize, want: 11},
		{name: "tiny limit keeps pipelining", memoryLimit: 64 << 20, chunkSize: chunkSize, want: minIngestSlots},
		{name: "huge limit caps slots", memoryLimit: 1 << 40, chunkSize: chunkSize, want: maxIngestSlots},
		{name: "small chunks cap slots", memoryLimit: math.MaxInt64, chunkSize: 1024, want: maxIngestSlots},
		{name: "zero chunk size", memoryLimit: 1536 << 20, chunkSize: 0, want: maxIngestSlots},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ingestSlotCount(tc.memoryLimit, tc.chunkSize); got != tc.want {
				t.Fatalf("ingestSlotCount(%d, %d) = %d, want %d", tc.memoryLimit, tc.chunkSize, got, tc.want)
			}
		})
	}
}

func TestIngestBufferPoolNeverExceedsBudget(t *testing.T) {
	tests := []struct {
		name    string
		slots   int
		workers int
	}{
		{name: "single slot", slots: 1, workers: 16},
		{name: "few slots", slots: 3, workers: 32},
		{name: "more slots than workers", slots: 8, workers: 4},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool := newIngestBufferPool(tc.slots)

			var held, peak atomic.Int64
			var seenMu sync.Mutex
			seen := map[*ingestBuffers]struct{}{}

			var wg sync.WaitGroup
			for w := 0; w < tc.workers; w++ {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					for i := 0; i < 200; i++ {
						var b *ingestBuffers
						if (worker+i)%2 == 0 {
							b = pool.acquire()
						} else {
							var ok bool
							if b, ok = pool.tryAcquire(); !ok {
								continue
							}
						}

						now := held.Add(1)
						for {
							old := peak.Load()
							if now <= old || peak.CompareAndSwap(old, now) {
								break
							}
						}

						seenMu.Lock()
						seen[b] = struct{}{}
						seenMu.Unlock()

						held.Add(-1)
						pool.release(b)
					}
				}(w)
			}
			wg.Wait()

			if got := peak.Load(); got > int64(tc.slots) {
				t.Fatalf("peak held buffers %d exceeds budget %d", got, tc.slots)
			}
			if len(seen) > tc.slots {
				t.Fatalf("allocated %d distinct buffers, budget %d", len(seen), tc.slots)
			}
			if len(pool.tokens) != 0 {
				t.Fatalf("%d tokens still held after all releases", len(pool.tokens))
			}
		})
	}
}

func TestIngestBufferPoolReuseAndDrain(t *testing.T) {
	pool := newIngestBufferPool(2)

	first := pool.acquire()
	pool.release(first)

	again := pool.acquire()
	if again != first {
		t.Fatal("released buffers were not reused")
	}
	pool.release(again)

	held := make([]*ingestBuffers, 0, 2)
	for i := 0; i < 2; i++ {
		b, ok := pool.tryAcquire()
		if !ok {
			t.Fatalf("tryAcquire %d failed with free budget", i)
		}
		held = append(held, b)
	}
	if _, ok := pool.tryAcquire(); ok {
		t.Fatal("tryAcquire succeeded beyond the budget")
	}
	for _, b := range held {
		pool.release(b)
	}
}

func TestIngestBufferPoolDrainReleasesPages(t *testing.T) {
	testutil.SetupServer(t)

	pool := newIngestBufferPool(1)

	b := pool.acquire()
	frames := newFrameBuffer(&b.frame, config.ChunkSize())
	copy(frames.payload(), bytes.Repeat([]byte{0xAB}, len(frames.payload())))
	pool.release(b)

	if err := pool.drain(); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if len(pool.idle) != 1 || len(pool.tokens) != 0 {
		t.Fatalf("drain changed the budget: idle=%d held=%d", len(pool.idle), len(pool.tokens))
	}

	reused := pool.acquire()
	defer pool.release(reused)
	if bytes.IndexByte(reused.frame, 0xAB) >= 0 {
		t.Fatal("drained buffer still holds ingested bytes")
	}
	if len(reused.out) < chunkHeaderLen {
		t.Fatalf("drained buffer lost its encoder header room: len(out)=%d", len(reused.out))
	}
}

func TestChunkObjectCompletesWhenBudgetExhausted(t *testing.T) {
	tests := []struct {
		name    string
		slots   int
		uploads int
		chunks  int
	}{
		{name: "one slot for all uploads", slots: 1, uploads: 12, chunks: 6},
		{name: "minimum budget", slots: minIngestSlots, uploads: 16, chunks: 5},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			pool := newIngestBufferPool(tc.slots)
			original := activeIngestBuffers
			activeIngestBuffers = func() *ingestBufferPool { return pool }
			t.Cleanup(func() { activeIngestBuffers = original })

			bodies := make([][]byte, tc.uploads)
			for i := range bodies {
				bodies[i] = bytes.Repeat(deterministicBytes(byte(i*tc.chunks+1), config.ChunkSize()), tc.chunks)
				for c := 0; c < tc.chunks; c++ {
					bodies[i][c*config.ChunkSize()] = byte(i)
					bodies[i][c*config.ChunkSize()+1] = byte(c)
				}
			}

			errs := make(chan error, tc.uploads)
			done := make(chan struct{})
			go func() {
				var wg sync.WaitGroup
				for _, body := range bodies {
					wg.Add(1)
					go func(body []byte) {
						defer wg.Done()
						ids, size, err := ChunkObject(bytes.NewReader(body), nil)
						if err == nil && size != int64(len(body)) {
							err = errChunkContentMismatch
						}
						UnpinChunks(ids)
						errs <- err
					}(body)
				}
				wg.Wait()
				close(done)
			}()

			select {
			case <-done:
			case <-time.After(30 * time.Second):
				t.Fatal("uploads deadlocked on an exhausted ingest budget")
			}

			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatalf("ChunkObject: %v", err)
				}
			}
			if len(pool.tokens) != 0 {
				t.Fatalf("%d ingest slots leaked", len(pool.tokens))
			}
		})
	}
}
