package storage

import (
	"hash"
	"io"
	"sync"
)

const (
	digestSegmentBytes = 256 << 10
	digestQueueDepth   = 64
)

type DigestReader struct {
	r      io.Reader
	digest hash.Hash
}

func NewDigestReader(r io.Reader, digest hash.Hash) *DigestReader {
	return &DigestReader{r: r, digest: digest}
}

func (d *DigestReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if n > 0 {
		_, _ = d.digest.Write(p[:n])
	}
	return n, err
}

func splitDigest(r io.Reader) (io.Reader, hash.Hash) {
	if d, ok := r.(*DigestReader); ok {
		return d.r, d.digest
	}
	return r, nil
}

func withDigest(r io.Reader, digest hash.Hash) io.Reader {
	if digest == nil {
		return r
	}
	return NewDigestReader(r, digest)
}

type digestSegment struct {
	data     []byte
	digested *sync.WaitGroup
}

type asyncDigest struct {
	digest   hash.Hash
	segments chan digestSegment
	done     chan struct{}
}

func startAsyncDigest(digest hash.Hash) *asyncDigest {
	if digest == nil {
		return nil
	}

	a := &asyncDigest{
		digest:   digest,
		segments: make(chan digestSegment, digestQueueDepth),
		done:     make(chan struct{}),
	}
	go a.run()
	return a
}

func (a *asyncDigest) run() {
	defer close(a.done)

	for segment := range a.segments {
		_, _ = a.digest.Write(segment.data)
		segment.digested.Done()
	}
}

func (a *asyncDigest) observer(digested *sync.WaitGroup) func([]byte) {
	if a == nil {
		return nil
	}

	return func(data []byte) {
		if len(data) == 0 {
			return
		}

		digested.Add(1)
		a.segments <- digestSegment{data: data, digested: digested}
	}
}

func (a *asyncDigest) stop() {
	if a == nil {
		return
	}

	close(a.segments)
	<-a.done
}
