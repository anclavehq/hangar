package storage

import (
	"errors"
	"sync"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/memlimit"
)

const (
	ingestBudgetPct       = 3
	unlimitedIngestBudget = 256 << 20
	minIngestSlots        = 2
	maxIngestSlots        = 64
)

type ingestBuffers struct {
	frame  []byte
	out    []byte
	seal   []byte
	region []byte
}

func newHeapIngestBuffers() *ingestBuffers {
	return &ingestBuffers{out: make([]byte, chunkHeaderLen)}
}

func (b *ingestBuffers) dropHeapPages() {
	b.frame = nil
	b.out = make([]byte, chunkHeaderLen)
	b.seal = nil
}

type ingestBufferPool struct {
	tokens chan struct{}
	idle   chan *ingestBuffers
}

func newIngestBufferPool(slots int) *ingestBufferPool {
	return &ingestBufferPool{
		tokens: make(chan struct{}, slots),
		idle:   make(chan *ingestBuffers, slots),
	}
}

func ingestSlotCount(memoryLimit int64, chunkSize int) int {
	budget := int64(unlimitedIngestBudget)
	if memlimit.IsLimited(memoryLimit) {
		budget = memoryLimit / 100 * ingestBudgetPct
	}
	return int(min(max(budget/int64(max(chunkSize, 1)), minIngestSlots), maxIngestSlots))
}

var activeIngestBuffers = sync.OnceValue(func() *ingestBufferPool {
	return newIngestBufferPool(ingestSlotCount(memlimit.Effective(), config.ChunkSize()))
})

func (p *ingestBufferPool) acquire() *ingestBuffers {
	p.tokens <- struct{}{}
	return p.take()
}

func (p *ingestBufferPool) tryAcquire() (*ingestBuffers, bool) {
	select {
	case p.tokens <- struct{}{}:
		return p.take(), true
	default:
		return nil, false
	}
}

func (p *ingestBufferPool) take() *ingestBuffers {
	select {
	case b := <-p.idle:
		return b
	default:
		return newIngestBuffers(config.ChunkSize())
	}
}

func (p *ingestBufferPool) release(b *ingestBuffers) {
	select {
	case p.idle <- b:
	default:
	}
	<-p.tokens
}

func (p *ingestBufferPool) drain() error {
	var idle []*ingestBuffers
	for len(idle) < cap(p.idle) {
		select {
		case b := <-p.idle:
			idle = append(idle, b)
			continue
		default:
		}
		break
	}

	var errs []error
	for _, b := range idle {
		if err := b.releasePages(); err != nil {
			errs = append(errs, err)
		}
		p.idle <- b
	}
	return errors.Join(errs...)
}
