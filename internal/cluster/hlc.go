package cluster

import (
	"sync"
	"time"
)

const hybridCounterBits = 16

// hybridClock issues clocks of wall milliseconds shifted left by 16 bits plus a counter. They
// never go back, even when the wall clock does, and jump past any clock observed from a peer.
type hybridClock struct {
	mu   sync.Mutex
	last uint64
	now  func() time.Time
}

func newHybridClock(now func() time.Time) *hybridClock {
	return &hybridClock{now: now}
}

func (c *hybridClock) next() uint64 {
	wall := uint64(c.now().UnixMilli()) << hybridCounterBits

	c.mu.Lock()
	defer c.mu.Unlock()

	if wall > c.last {
		c.last = wall
	} else {
		c.last++
	}
	return c.last
}

func (c *hybridClock) observe(clock uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if clock > c.last {
		c.last = clock
	}
}

func clockTime(clock uint64) time.Time {
	return time.UnixMilli(int64(clock >> hybridCounterBits))
}

func clockAt(t time.Time) uint64 {
	return uint64(t.UnixMilli()) << hybridCounterBits
}

type ballot struct {
	clock  uint64
	origin string
}

func (b ballot) newerThan(other ballot) bool {
	if b.clock != other.clock {
		return b.clock > other.clock
	}
	return b.origin > other.origin
}
