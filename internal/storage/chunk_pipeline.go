package storage

import (
	"context"
	"crypto/cipher"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"sync"
	"sync/atomic"

	"github.com/zeebo/blake3"

	"github.com/anclavehq/hangar/internal/config"
)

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
	buffers  *ingestBuffers
	frames   *frameBuffer
	encoder  *chunkEncoder
	digested sync.WaitGroup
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
	done      chan error
	failed    atomic.Bool
	hasher    *blake3.Hasher
	digest    *asyncDigest
	ids       []string
}

func startChunkPipeline(enc *EncryptParams, sink chunkSink, hasher *blake3.Hasher, digest hash.Hash, guard IngestGuard) (*chunkPipeline, error) {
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
		done:      make(chan error, 1),
		hasher:    hasher,
		digest:    startAsyncDigest(digest),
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
		p.release(job.slot)
	}
	p.done <- err
}

func (p *chunkPipeline) acquire() (*chunkSlot, error) {
	buffers, err := p.buffers.acquire(p.guard.context())
	if err != nil {
		return nil, err
	}

	return &chunkSlot{
		buffers: buffers,
		frames:  newFrameBuffer(&buffers.frame, p.chunkSize),
		encoder: newBufferedChunkEncoder(p.enc, p.aead, buffers),
	}, nil
}

func (p *chunkPipeline) submit(job chunkJob) {
	p.jobs <- job
}

func (p *chunkPipeline) release(slot *chunkSlot) {
	slot.digested.Wait()
	p.buffers.release(slot.buffers)
}

func (p *chunkPipeline) finish() ([]string, string, error) {
	close(p.jobs)
	err := <-p.done
	p.digest.stop()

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

	body, digest := splitDigest(r)
	pipe, err := startChunkPipeline(enc, newChunkSink(ActiveChunkStore()), hasher, digest, guard)
	if err != nil {
		return nil, "", 0, err
	}

	totalSize, err := feedChunkPipeline(pipe, body)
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
	body := &peekReader{r: r}

	var totalSize int64
	for localIdx := uint64(0); !pipe.failed.Load(); localIdx++ {
		more, err := body.awaitData()
		if err != nil {
			return 0, fmt.Errorf("read object body: %w", err)
		}
		if !more {
			break
		}

		slot, err := pipe.acquire()
		if err != nil {
			return 0, err
		}

		n, readErr := slot.frames.fill(body, pipe.digest.observer(&slot.digested))
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			pipe.release(slot)
			return 0, fmt.Errorf("read object body: %w", readErr)
		}

		totalSize += int64(n)

		if err := pipe.guard.consume(int64(n)); err != nil {
			pipe.release(slot)
			return 0, err
		}

		id, payload, encErr := slot.encoder.encode(slot.frames.frame()[:chunkHeaderLen+n], localIdx)
		if encErr != nil {
			pipe.release(slot)
			return 0, encErr
		}

		pipe.submit(chunkJob{id: id, plain: slot.frames.payload()[:n], payload: payload, sealed: pipe.enc != nil, slot: slot})

		if readErr != nil {
			break
		}
	}

	return totalSize, nil
}

type peekReader struct {
	r       io.Reader
	next    [1]byte
	hasNext bool
}

func (p *peekReader) awaitData() (bool, error) {
	if p.hasNext {
		return true, nil
	}

	n, err := io.ReadFull(p.r, p.next[:])
	if n == 1 {
		p.hasNext = true
		return true, nil
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return false, nil
	}
	return false, err
}

func (p *peekReader) Read(b []byte) (int, error) {
	if !p.hasNext {
		return p.r.Read(b)
	}
	if len(b) == 0 {
		return 0, nil
	}

	b[0] = p.next[0]
	p.hasNext = false
	return 1, nil
}
