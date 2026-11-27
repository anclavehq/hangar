package storage

import (
	"bytes"
	"context"
	"errors"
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
		{name: "no memory limit", memoryLimit: math.MaxInt64, chunkSize: chunkSize, want: 31},
		{name: "2 GiB container soft limit", memoryLimit: 1536 << 20, chunkSize: chunkSize, want: 5},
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

func TestIngestSlotsFitMemoryBudget(t *testing.T) {
	tests := []struct {
		name        string
		memoryLimit int64
		chunkSize   int
	}{
		{name: "2 GiB container", memoryLimit: 1536 << 20, chunkSize: 4 << 20},
		{name: "8 GiB container", memoryLimit: 6 << 30, chunkSize: 4 << 20},
		{name: "16 MiB chunks", memoryLimit: 6 << 30, chunkSize: 16 << 20},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			budget := tc.memoryLimit / 100 * ingestBudgetPct
			slots := int64(ingestSlotCount(tc.memoryLimit, tc.chunkSize))

			footprint := int64(chunkHeaderLen+tc.chunkSize) + int64(chunkHeaderLen+zstdEncoder.MaxEncodedSize(tc.chunkSize))
			if slots > minIngestSlots && slots*footprint > budget {
				t.Fatalf("%d slots of %d bytes = %d, budget %d", slots, footprint, slots*footprint, budget)
			}
		})
	}
}

func TestIngestBufferAcquireHonoursContextAndTimeout(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		cancel  bool
		wantErr error
	}{
		{name: "request canceled while waiting", timeout: time.Minute, cancel: true, wantErr: context.Canceled},
		{name: "bounded wait expires", timeout: 20 * time.Millisecond, wantErr: ErrIngestBusy},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prev := ingestAcquireTimeout
			ingestAcquireTimeout = tc.timeout
			t.Cleanup(func() { ingestAcquireTimeout = prev })

			pool := newIngestBufferPool(1)
			held := mustAcquire(t, pool)
			defer pool.release(held)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				time.AfterFunc(20*time.Millisecond, cancel)
			}

			done := make(chan error, 1)
			go func() {
				_, err := pool.acquire(ctx)
				done <- err
			}()

			select {
			case err := <-done:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("acquire err=%v want %v", err, tc.wantErr)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("acquire blocked past its context and timeout")
			}

			if len(pool.tokens) != 1 {
				t.Fatalf("failed acquire leaked a token: held=%d", len(pool.tokens))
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
							b = mustAcquire(t, pool)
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

	first := mustAcquire(t, pool)
	pool.release(first)

	again := mustAcquire(t, pool)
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

	b := mustAcquire(t, pool)
	frames := newFrameBuffer(&b.frame, config.ChunkSize())
	copy(frames.payload(), bytes.Repeat([]byte{0xAB}, len(frames.payload())))
	pool.release(b)

	if err := pool.drain(); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if len(pool.idle) != 1 || len(pool.tokens) != 0 {
		t.Fatalf("drain changed the budget: idle=%d held=%d", len(pool.idle), len(pool.tokens))
	}

	reused := mustAcquire(t, pool)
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

func mustAcquire(t testing.TB, pool *ingestBufferPool) *ingestBuffers {
	b, err := pool.acquire(context.Background())
	if err != nil {
		t.Errorf("acquire: %v", err)
	}
	return b
}

func TestChunkObjectGivesUpWhenNoBufferFrees(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		ctx     func() context.Context
		wantErr error
	}{
		{name: "client went away", timeout: time.Minute, ctx: func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}, wantErr: context.Canceled},
		{name: "every buffer held by slow uploads", timeout: 20 * time.Millisecond, ctx: context.Background, wantErr: ErrIngestBusy},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			setupChunker(t, false)

			prev := ingestAcquireTimeout
			ingestAcquireTimeout = tc.timeout
			t.Cleanup(func() { ingestAcquireTimeout = prev })

			pool := newIngestBufferPool(1)
			original := activeIngestBuffers
			activeIngestBuffers = func() *ingestBufferPool { return pool }
			t.Cleanup(func() { activeIngestBuffers = original })

			held := mustAcquire(t, pool)
			defer pool.release(held)

			_, _, _, err := chunkObject(bytes.NewReader(distinctChunkBody(3)), nil, nil, IngestGuard{Ctx: tc.ctx()})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("chunkObject err=%v want %v", err, tc.wantErr)
			}
			if len(pool.tokens) != 1 {
				t.Fatalf("tokens held=%d want only the slow upload's", len(pool.tokens))
			}
		})
	}
}
