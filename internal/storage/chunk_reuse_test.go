package storage

import (
	"errors"
	"testing"
)

type reusableStore struct {
	ChunkStore
	reused []string
	err    error
}

func (s *reusableStore) Reuse(hash string) error {
	s.reused = append(s.reused, hash)
	return s.err
}

func TestReuseChunkRestoresQuorumOnDistributedStores(t *testing.T) {
	store := &reusableStore{err: ErrDrivesUnavailable}

	err := ReuseChunk(store, "abc")

	if !errors.Is(err, ErrDrivesUnavailable) || len(store.reused) != 1 || store.reused[0] != "abc" {
		t.Fatalf("err = %v, reused = %v", err, store.reused)
	}
}

func TestReuseChunkIsANoOpOnPlainStores(t *testing.T) {
	if err := ReuseChunk(LocalChunkStore{}, "abc"); err != nil {
		t.Fatal(err)
	}
}
