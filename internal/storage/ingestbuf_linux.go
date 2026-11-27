package storage

import (
	"fmt"
	"syscall"
)

func newIngestBuffers(chunkSize int) *ingestBuffers {
	frameLen := chunkHeaderLen + chunkSize
	outLen := chunkHeaderLen + zstdEncoder.MaxEncodedSize(chunkSize)

	region, err := syscall.Mmap(-1, 0, frameLen+outLen, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return newHeapIngestBuffers()
	}

	_ = syscall.Madvise(region, syscall.MADV_NOHUGEPAGE)

	return &ingestBuffers{
		frame:  region[:frameLen:frameLen],
		out:    region[frameLen : frameLen+chunkHeaderLen : frameLen+outLen],
		region: region,
	}
}

func (b *ingestBuffers) releasePages() error {
	if b.region == nil {
		b.dropHeapPages()
		return nil
	}

	if err := syscall.Madvise(b.region, syscall.MADV_DONTNEED); err != nil {
		return fmt.Errorf("release %d bytes of ingest buffer pages: %w", len(b.region), err)
	}
	b.seal = nil
	return nil
}
