package database

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
)

var ErrClosed = errors.New("database closed")

const (
	gateSlotCount = 64
	cacheLineSize = 128
)

type gateSlot struct {
	inflight atomic.Int64
	_        [cacheLineSize - 8]byte
}

type closeGate struct {
	closed  atomic.Bool
	_       [cacheLineSize - 4]byte
	slots   [gateSlotCount]gateSlot
	next    atomic.Uint32
	local   sync.Pool
	drained chan struct{}
}

func newCloseGate() *closeGate {
	g := &closeGate{drained: make(chan struct{}, 1)}
	g.local.New = func() any {
		return &g.slots[g.next.Add(1)%gateSlotCount]
	}
	return g
}

func (g *closeGate) enter(op string) (*gateSlot, error) {
	slot := g.local.Get().(*gateSlot)
	slot.inflight.Add(1)
	g.local.Put(slot)

	if g.closed.Load() {
		g.leave(slot)
		return nil, fmt.Errorf("%s: %w", op, ErrClosed)
	}
	return slot, nil
}

func (g *closeGate) leave(slot *gateSlot) {
	if slot.inflight.Add(-1) != 0 || !g.closed.Load() {
		return
	}

	select {
	case g.drained <- struct{}{}:
	default:
	}
}

func (g *closeGate) shut() bool {
	if !g.closed.CompareAndSwap(false, true) {
		return false
	}

	for g.inflight() != 0 {
		<-g.drained
	}
	return true
}

func (g *closeGate) inflight() int64 {
	var total int64
	for i := range g.slots {
		total += g.slots[i].inflight.Load()
	}
	return total
}

type gateHold struct {
	gate     *closeGate
	slot     *gateSlot
	released bool
}

func (h *gateHold) release() {
	if h.released {
		return
	}
	h.released = true
	h.gate.leave(h.slot)
}
