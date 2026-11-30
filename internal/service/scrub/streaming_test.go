package scrub

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/testutil"
)

func TestRunVerifiesLargeChunkWithBoundedMemory(t *testing.T) {
	testutil.SetupServer(t)

	const chunkBytes = 48 << 20
	payload := bytes.Repeat([]byte("0123456789abcdef"), chunkBytes/16)
	writeChunk(t, hashOf(payload), payload)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	stats, err := Run(Opts{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	runtime.ReadMemStats(&after)

	if stats.TotalChunks != 1 || stats.Corrupted != 0 {
		t.Fatalf("stats = %+v, want one clean chunk", stats)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8<<20 {
		t.Fatalf("scrub allocated %d bytes for a %d byte chunk", allocated, chunkBytes)
	}
}

func TestRunThrottleHonoursCancellation(t *testing.T) {
	tests := []struct {
		name   string
		cancel func(cancel context.CancelFunc)
	}{
		{name: "cancel during throttle", cancel: func(cancel context.CancelFunc) {
			time.AfterFunc(100*time.Millisecond, cancel)
		}},
		{name: "already cancelled", cancel: func(cancel context.CancelFunc) { cancel() }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)

			for i := range 3 {
				payload := bytes.Repeat([]byte{byte(i + 1)}, 4096)
				writeChunk(t, hashOf(payload), payload)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.cancel(cancel)

			done := make(chan error, 1)
			go func() {
				_, err := Run(Opts{Context: ctx, RateBytesPerSec: 1})
				done <- err
			}()

			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Run err = %v, want context.Canceled", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("Run did not stop after cancellation")
			}
		})
	}
}
