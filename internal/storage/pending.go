package storage

import (
	"sync"
	"sync/atomic"
)

const (
	pinShardCount = 256
	fnvOffset32   = 2166136261
	fnvPrime32    = 16777619
)

type pinShard struct {
	mu      sync.Mutex
	counts  map[string]int
	touched map[string]struct{}
}

var (
	pinShards   [pinShardCount]pinShard
	sweepActive atomic.Bool
	sweepMu     sync.Mutex
)

func init() {
	for i := range pinShards {
		pinShards[i].counts = make(map[string]int)
		pinShards[i].touched = make(map[string]struct{})
	}
}

func chunkKeyHash(hash string) uint32 {
	h := uint32(fnvOffset32)
	for i := 0; i < len(hash); i++ {
		h ^= uint32(hash[i])
		h *= fnvPrime32
	}
	return h
}

func shardFor(hash string) *pinShard {
	return &pinShards[chunkKeyHash(hash)%pinShardCount]
}

func PinChunk(hash string) {
	if hash == "" {
		return
	}

	s := shardFor(hash)
	s.mu.Lock()
	s.counts[hash]++
	if sweepActive.Load() {
		s.touched[hash] = struct{}{}
	}
	s.mu.Unlock()
}

func PinChunks(hashes []string) {
	for _, h := range hashes {
		PinChunk(h)
	}
}

func UnpinChunks(hashes []string) {
	for _, h := range hashes {
		unpinChunk(h)
	}
}

func unpinChunk(hash string) {
	if hash == "" {
		return
	}

	s := shardFor(hash)
	s.mu.Lock()
	defer s.mu.Unlock()

	if sweepActive.Load() {
		s.touched[hash] = struct{}{}
	}

	n := s.counts[hash]
	if n <= 1 {
		delete(s.counts, hash)
		return
	}
	s.counts[hash] = n - 1
}

func IsChunkPinned(hash string) bool {
	s := shardFor(hash)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[hash] > 0
}

func BeginChunkSweep() {
	sweepMu.Lock()
	resetTouched()
	sweepActive.Store(true)
}

func EndChunkSweep() {
	sweepActive.Store(false)
	resetTouched()
	sweepMu.Unlock()
}

func resetTouched() {
	for i := range pinShards {
		s := &pinShards[i]
		s.mu.Lock()
		clear(s.touched)
		s.mu.Unlock()
	}
}

func RemoveChunkIfUnpinned(hash string, remove func() error) (bool, error) {
	s := shardFor(hash)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.counts[hash] > 0 {
		return false, nil
	}
	if _, ok := s.touched[hash]; ok {
		return false, nil
	}

	if err := remove(); err != nil {
		return false, err
	}
	return true, nil
}

func IsChunkSweepable(hash string) bool {
	s := shardFor(hash)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.counts[hash] > 0 {
		return false
	}
	_, touched := s.touched[hash]
	return !touched
}

// MarkChunkTouched records that a writer reused the chunk stored under key while a sweep runs, so
// the sweep keeps it even when no record it marked holds it yet.
func MarkChunkTouched(key string) {
	if key == "" || !sweepActive.Load() {
		return
	}
	s := shardFor(key)
	s.mu.Lock()
	s.touched[key] = struct{}{}
	s.mu.Unlock()
}

// HeldChunks returns the chunks pinned by writes in flight on this node, and the ones touched
// since the sweep began.
func HeldChunks() []string {
	var out []string
	for i := range pinShards {
		s := &pinShards[i]
		s.mu.Lock()
		for hash := range s.counts {
			out = append(out, hash)
		}
		for hash := range s.touched {
			out = append(out, hash)
		}
		s.mu.Unlock()
	}
	return out
}
