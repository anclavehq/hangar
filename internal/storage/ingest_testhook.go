package storage

import "time"

func SaturateIngestBuffersForTest(wait time.Duration) (restore func()) {
	pool := newIngestBufferPool(1)
	held, _ := pool.tryAcquire()

	previousPool, previousWait := activeIngestBuffers, ingestAcquireTimeout
	activeIngestBuffers = func() *ingestBufferPool { return pool }
	ingestAcquireTimeout = wait

	return func() {
		activeIngestBuffers, ingestAcquireTimeout = previousPool, previousWait
		pool.release(held)
	}
}
