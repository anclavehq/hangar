package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/memlimit"
)

const (
	ingestBudgetPct       = 3
	unlimitedIngestBudget = 256 << 20
	minIngestSlots        = 2
	maxIngestSlots        = 64
)

var ErrIngestBusy = errors.New("ingest buffers busy")

var ingestAcquireTimeout = 15 * time.Second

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
	return int(min(max(budget/ingestSlotBytes(chunkSize), minIngestSlots), maxIngestSlots))
}

func ingestSlotBytes(chunkSize int) int64 {
	chunkSize = max(chunkSize, 1)
	frameLen := chunkHeaderLen + chunkSize
	outLen := chunkHeaderLen + zstdEncoder.MaxEncodedSize(chunkSize)
	return int64(frameLen + outLen)
}

var activeIngestBuffers = sync.OnceValue(func() *ingestBufferPool {
	return newIngestBufferPool(ingestSlotCount(memlimit.Effective(), config.ChunkSize()))
})

func IngestSaturated() bool {
	return activeIngestBuffers().saturated()
}

func (p *ingestBufferPool) saturated() bool {
	return len(p.tokens) == cap(p.tokens)
}

func (p *ingestBufferPool) acquire(ctx context.Context) (*ingestBuffers, error) {
	select {
	case p.tokens <- struct{}{}:
		return p.take(), nil
	default:
	}

	timer := time.NewTimer(ingestAcquireTimeout)
	defer timer.Stop()

	select {
	case p.tokens <- struct{}{}:
		return p.take(), nil
	case <-ctx.Done():
		return nil, fmt.Errorf("wait for ingest buffer: %w", ctx.Err())
	case <-timer.C:
		return nil, fmt.Errorf("%w: no buffer freed within %s", ErrIngestBusy, ingestAcquireTimeout)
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
	b.seal = nil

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
