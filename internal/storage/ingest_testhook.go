package storage

import (
	"context"
	"time"
)

func SaturateIngestBuffersForTest(wait time.Duration) (restore func()) {
	pool := newIngestBufferPool(1)
	held, _ := pool.acquire(context.Background())

	previousPool, previousWait := activeIngestBuffers, ingestAcquireTimeout
	activeIngestBuffers = func() *ingestBufferPool { return pool }
	ingestAcquireTimeout = wait

	return func() {
		activeIngestBuffers, ingestAcquireTimeout = previousPool, previousWait
		pool.release(held)
	}
}
