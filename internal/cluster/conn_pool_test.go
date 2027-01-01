package cluster

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPooledConnectionSurvivesCallsCanceledAsTheyEnd(t *testing.T) {
	secret := testSecret(0x51)
	peer := startFakePeer(t, "peer", secret)
	pool := NewConnPool(Dialer{Self: "self", Secret: secret}, func(NodeID) string { return peer.addr })
	t.Cleanup(pool.Close)

	store := &ClusteredChunkStore{pool: pool}
	hash, payload := v3ChunkPayload(bytes.Repeat([]byte("chunk sent while other calls end "), 2048))
	const callers, calls = 8, 200
	var failed atomic.Int64
	var firstErr atomic.Value
	var wg sync.WaitGroup
	for range callers {
		wg.Go(func() {
			for range calls {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := store.sendChunk(ctx, "peer", hash, payload)
				cancel()
				if err != nil && failed.Add(1) == 1 {
					firstErr.Store(err)
				}
			}
		})
	}
	wg.Wait()

	if n := failed.Load(); n > 0 {
		t.Fatalf("%d of %d calls failed on a healthy peer, first: %v", n, callers*calls, firstErr.Load())
	}
}

func TestLostConnectionOnlyWhenTheCallerStillWaits(t *testing.T) {
	live := context.Background()
	done, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{name: "connection closed under a live call", ctx: live, err: context.Canceled, want: true},
		{name: "caller gave up", ctx: done, err: context.Canceled},
		{name: "deadline", ctx: live, err: context.DeadlineExceeded},
		{name: "remote refusal", ctx: live, err: errors.New("put metadata on b: no live lease")},
		{name: "success", ctx: live},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := lostConnection(tt.ctx, tt.err); got != tt.want {
				t.Fatalf("lostConnection = %v, want %v", got, tt.want)
			}
		})
	}
}
