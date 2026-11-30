package storage

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sync"
)

var (
	errChunkCollisionLimit  = errors.New("chunk id collision probes exhausted")
	errChunkContentMismatch = errors.New("chunk content mismatch")
)

type chunkMatch uint8

const (
	chunkAbsent chunkMatch = iota
	chunkIdentical
	chunkDifferent
)

const chunkClaimShardCount = 256

type chunkClaimShard struct {
	mu       sync.Mutex
	inflight map[string]chan struct{}
}

var chunkClaimShards [chunkClaimShardCount]chunkClaimShard

func init() {
	for i := range chunkClaimShards {
		chunkClaimShards[i].inflight = make(map[string]chan struct{})
	}
}

func claimChunk(id string) func() {
	s := &chunkClaimShards[chunkKeyHash(id)%chunkClaimShardCount]

	for {
		s.mu.Lock()
		busy, taken := s.inflight[id]
		if !taken {
			done := make(chan struct{})
			s.inflight[id] = done
			s.mu.Unlock()

			return func() {
				s.mu.Lock()
				delete(s.inflight, id)
				s.mu.Unlock()
				close(done)
			}
		}
		s.mu.Unlock()

		<-busy
	}
}

func placeChunk(sink chunkSink, job chunkJob) (string, error) {
	for probe := 0; probe <= maxChunkCollisionProbes; probe++ {
		id := collisionChunkID(job.id, probe)
		PinChunk(id)

		placed, err := placeChunkAt(sink, id, job)
		if err != nil {
			unpinChunk(id)
			return "", fmt.Errorf("place chunk %s: %w", id, err)
		}
		if placed {
			return id, nil
		}

		unpinChunk(id)
	}

	return "", fmt.Errorf("%w: %s", errChunkCollisionLimit, job.id)
}

func placeChunkAt(sink chunkSink, id string, job chunkJob) (bool, error) {
	release := claimChunk(id)

	match, err := matchExistingChunk(sink, id, job)
	if err != nil {
		release()
		return false, err
	}

	switch match {
	case chunkAbsent:
		return true, sink.put(id, job.payload, release)
	case chunkIdentical:
		release()
		return true, sink.reuse(id, job.payload)
	default:
		release()
		return false, nil
	}
}

func matchExistingChunk(sink chunkSink, id string, job chunkJob) (chunkMatch, error) {
	rc, err := sink.open(id)
	if errors.Is(err, ErrChunkNotFound) {
		return chunkAbsent, nil
	}
	if err != nil {
		return 0, fmt.Errorf("open existing chunk: %w", err)
	}
	defer rc.Close()

	if job.sealed {
		return readerMatches(rc, job.payload)
	}
	return plainChunkMatches(rc, job.plain)
}

func plainChunkMatches(stored io.Reader, plain []byte) (chunkMatch, error) {
	var header [chunkHeaderLen]byte
	if _, err := io.ReadFull(stored, header[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return chunkDifferent, nil
		}
		return 0, fmt.Errorf("read existing chunk header: %w", err)
	}

	flags, err := parseChunkHeader(ChunkLayoutV3, header[:])
	if err != nil || flags&chunkFlagSealed != 0 {
		return chunkDifferent, nil
	}

	if flags&chunkFlagZstd == 0 {
		return readerMatches(stored, plain)
	}
	return zstdChunkMatches(stored, plain)
}

func zstdChunkMatches(body io.Reader, plain []byte) (chunkMatch, error) {
	decoder := GetZstdDecoder()
	defer PutZstdDecoder(decoder)

	source := &sourceErrorReader{r: body}
	if err := decoder.Reset(source); err != nil {
		if source.err != nil {
			return 0, fmt.Errorf("read existing chunk: %w", source.err)
		}
		return chunkDifferent, nil
	}

	match, err := readerMatches(decoder, plain)
	if err == nil {
		return match, nil
	}
	if source.err != nil {
		return 0, fmt.Errorf("read existing chunk: %w", source.err)
	}
	return chunkDifferent, nil
}

func readerMatches(r io.Reader, want []byte) (chunkMatch, error) {
	matcher := &contentMatcher{want: want}

	_, err := io.Copy(matcher, r)
	if errors.Is(err, errChunkContentMismatch) {
		return chunkDifferent, nil
	}
	if err != nil {
		return 0, fmt.Errorf("compare existing chunk: %w", err)
	}

	if matcher.matched != len(want) {
		return chunkDifferent, nil
	}
	return chunkIdentical, nil
}

type contentMatcher struct {
	want    []byte
	matched int
}

func (m *contentMatcher) Write(p []byte) (int, error) {
	rest := m.want[m.matched:]
	if len(p) > len(rest) || !bytes.Equal(p, rest[:len(p)]) {
		return 0, errChunkContentMismatch
	}

	m.matched += len(p)
	return len(p), nil
}
