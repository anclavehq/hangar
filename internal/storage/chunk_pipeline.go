package storage

import (
	"context"
	"crypto/cipher"
	"encoding/hex"
	"fmt"
	"io"
	"sync/atomic"

	"github.com/zeebo/blake3"

	"github.com/sowahq/hangar/internal/config"
)

const chunkPipelineSlots = 2

type SpaceReservation interface {
	Consume(n int64) error
}

type IngestGuard struct {
	Ctx   context.Context
	Space SpaceReservation
}

func (g IngestGuard) context() context.Context {
	if g.Ctx == nil {
		return context.Background()
	}
	return g.Ctx
}

func (g IngestGuard) consume(n int64) error {
	if g.Space == nil {
		return nil
	}
	return g.Space.Consume(n)
}

type chunkSlot struct {
	buffers *ingestBuffers
	frames  *frameBuffer
	encoder *chunkEncoder
}

type chunkJob struct {
	id      string
	plain   []byte
	payload []byte
	sealed  bool
	slot    *chunkSlot
}

type chunkPipeline struct {
	enc       *EncryptParams
	aead      cipher.AEAD
	chunkSize int
	guard     IngestGuard
	buffers   *ingestBufferPool
	sink      chunkSink
	jobs      chan chunkJob
	free      chan *chunkSlot
	done      chan error
	slots     int
	failed    atomic.Bool
	hasher    *blake3.Hasher
	ids       []string
}

func startChunkPipeline(enc *EncryptParams, sink chunkSink, hasher *blake3.Hasher, guard IngestGuard) (*chunkPipeline, error) {
	aead, err := newChunkAEAD(enc)
	if err != nil {
		return nil, err
	}

	p := &chunkPipeline{
		enc:       enc,
		aead:      aead,
		chunkSize: config.ChunkSize(),
		guard:     guard,
		buffers:   activeIngestBuffers(),
		sink:      sink,
		jobs:      make(chan chunkJob),
		free:      make(chan *chunkSlot, chunkPipelineSlots),
		done:      make(chan error, 1),
		hasher:    hasher,
	}
	go p.write()
	return p, nil
}

func (p *chunkPipeline) write() {
	var err error
	for job := range p.jobs {
		if p.hasher != nil {
			_, _ = p.hasher.Write(job.plain)
		}

		if err == nil {
			id, placeErr := placeChunk(p.sink, job)
			if placeErr != nil {
				err = fmt.Errorf("store chunk %s: %w", job.id, placeErr)
				p.failed.Store(true)
			} else {
				p.ids = append(p.ids, id)
			}
		}
		p.free <- job.slot
	}
	p.done <- err
}

func (p *chunkPipeline) acquire() (*chunkSlot, error) {
	select {
	case slot := <-p.free:
		return slot, nil
	default:
	}

	if p.slots == 0 {
		buffers, err := p.buffers.acquire(p.guard.context())
		if err != nil {
			return nil, err
		}
		return p.newSlot(buffers), nil
	}

	if p.slots < chunkPipelineSlots {
		if buffers, ok := p.buffers.tryAcquire(); ok {
			return p.newSlot(buffers), nil
		}
	}
	return <-p.free, nil
}

func (p *chunkPipeline) newSlot(buffers *ingestBuffers) *chunkSlot {
	p.slots++
	return &chunkSlot{
		buffers: buffers,
		frames:  newFrameBuffer(&buffers.frame, p.chunkSize),
		encoder: newBufferedChunkEncoder(p.enc, p.aead, buffers),
	}
}

func (p *chunkPipeline) submit(job chunkJob) {
	p.jobs <- job
}

func (p *chunkPipeline) giveBack(slot *chunkSlot) {
	p.free <- slot
}

func (p *chunkPipeline) finish() ([]string, string, error) {
	close(p.jobs)
	err := <-p.done

	for i := 0; i < p.slots; i++ {
		p.buffers.release((<-p.free).buffers)
	}

	if flushErr := p.sink.flush(); err == nil {
		err = flushErr
	}
	if p.hasher == nil {
		return p.ids, "", err
	}
	return p.ids, hex.EncodeToString(p.hasher.Sum(nil)), err
}

func ChunkAndHashOpts(r io.Reader, chunkDir string, enc *EncryptParams) ([]string, string, int64, error) {
	return chunkObject(r, enc, blake3.New(), IngestGuard{})
}

func ChunkObject(r io.Reader, enc *EncryptParams) ([]string, int64, error) {
	ids, _, size, err := chunkObject(r, enc, nil, IngestGuard{})
	return ids, size, err
}

func chunkObject(r io.Reader, enc *EncryptParams, hasher *blake3.Hasher, guard IngestGuard) ([]string, string, int64, error) {
	defer serverActivity.begin()()
	defer writeActivity.begin()()

	pipe, err := startChunkPipeline(enc, newChunkSink(ActiveChunkStore()), hasher, guard)
	if err != nil {
		return nil, "", 0, err
	}

	totalSize, err := feedChunkPipeline(pipe, r)
	chunkIDs, objectHash, finishErr := pipe.finish()
	if err == nil {
		err = finishErr
	}
	if err != nil {
		UnpinChunks(chunkIDs)
		return nil, "", 0, err
	}

	return chunkIDs, objectHash, totalSize, nil
}

func feedChunkPipeline(pipe *chunkPipeline, r io.Reader) (int64, error) {
	var totalSize int64
	for localIdx := uint64(0); !pipe.failed.Load(); localIdx++ {
		slot, err := pipe.acquire()
		if err != nil {
			return 0, err
		}

		n, readErr := slot.frames.fill(r)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			pipe.giveBack(slot)
			return 0, fmt.Errorf("read object body: %w", readErr)
		}
		if n == 0 {
			pipe.giveBack(slot)
			break
		}

		totalSize += int64(n)

		if err := pipe.guard.consume(int64(n)); err != nil {
			pipe.giveBack(slot)
			return 0, err
		}

		id, payload, encErr := slot.encoder.encode(slot.frames.frame()[:chunkHeaderLen+n], localIdx)
		if encErr != nil {
			pipe.giveBack(slot)
			return 0, encErr
		}

		pipe.submit(chunkJob{id: id, plain: slot.frames.payload()[:n], payload: payload, sealed: pipe.enc != nil, slot: slot})

		if readErr != nil {
			break
		}
	}

	return totalSize, nil
}
