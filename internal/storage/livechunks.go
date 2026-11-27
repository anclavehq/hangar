package storage

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"

	"github.com/zeebo/blake3"

	"github.com/sowahq/hangar/internal/database"
)

const (
	liveBloomBitsPerRef = 16
	liveBloomHashes     = 8
	liveBloomMinBits    = 1024
)

var liveChunkPrefixes = []string{metadataPrefix, versionPrefix, mpuPartPrefix}

type chunkRefRecord struct {
	ChunkHashes []string `json:"chunk_hashes"`
}

type LiveChunkSet struct {
	bits    []uint64
	numBits uint64
}

func newLiveChunkSet(expectedRefs int) *LiveChunkSet {
	numBits := uint64(expectedRefs) * liveBloomBitsPerRef
	if numBits < liveBloomMinBits {
		numBits = liveBloomMinBits
	}
	words := (numBits + 63) / 64
	return &LiveChunkSet{bits: make([]uint64, words), numBits: words * 64}
}

func bloomKey(hash string) [32]byte {
	var key [32]byte
	if len(hash) == hex.EncodedLen(len(key)) {
		if _, err := hex.Decode(key[:], []byte(hash)); err == nil {
			return key
		}
	}
	return blake3.Sum256([]byte(hash))
}

func (s *LiveChunkSet) positions(key [32]byte) [liveBloomHashes]uint64 {
	h1 := binary.LittleEndian.Uint64(key[0:8])
	h2 := binary.LittleEndian.Uint64(key[8:16]) | 1

	var out [liveBloomHashes]uint64
	for i := range out {
		out[i] = (h1 + uint64(i)*h2) % s.numBits
	}
	return out
}

func (s *LiveChunkSet) add(hash string) {
	s.addKey(bloomKey(hash))
}

func (s *LiveChunkSet) addRef(ref chunkRef) {
	s.addKey(ref.bloomKey())
}

func (s *LiveChunkSet) addKey(key [32]byte) {
	for _, p := range s.positions(key) {
		s.bits[p/64] |= 1 << (p % 64)
	}
}

func (s *LiveChunkSet) MayContain(hash string) bool {
	for _, p := range s.positions(bloomKey(hash)) {
		if s.bits[p/64]&(1<<(p%64)) == 0 {
			return false
		}
	}
	return true
}

func BuildLiveChunkSet() (*LiveChunkSet, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}

	snap := db.NewSnapshot()
	defer snap.Close()

	refs := 0
	if err := scanLiveChunkRefs(snap, func(chunkRef) { refs++ }); err != nil {
		return nil, fmt.Errorf("count live chunk refs: %w", err)
	}

	set := newLiveChunkSet(refs)
	if err := scanLiveChunkRefs(snap, set.addRef); err != nil {
		return nil, fmt.Errorf("mark live chunks: %w", err)
	}
	return set, nil
}

func ForEachLiveChunkRef(fn func(hash string)) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	snap := db.NewSnapshot()
	defer snap.Close()

	return scanLiveChunkRefs(snap, func(ref chunkRef) { fn(ref.String()) })
}

func scanLiveChunkRefs(snap *database.Snapshot, fn func(chunkRef)) error {
	return scanRecords(snap, liveChunkPrefixes, func(raw []byte) error {
		return visitChunkRefs(raw, fn)
	})
}

func scanRecords(snap *database.Snapshot, prefixes []string, fn func(raw []byte) error) error {
	for _, prefix := range prefixes {
		if err := scanPrefixRecords(snap, prefix, fn); err != nil {
			return err
		}
	}
	return nil
}

func scanPrefixRecords(snap *database.Snapshot, prefix string, fn func(raw []byte) error) error {
	it, err := snap.NewIteratorWithPrefix([]byte(prefix))
	if err != nil {
		return fmt.Errorf("iterate %s: %w", prefix, err)
	}

	for it.First(); it.Valid(); it.Next() {
		if err := fn(it.Value()); err != nil {
			_ = it.Close()
			return fmt.Errorf("decode record %q: %w", it.Key(), err)
		}
	}

	if err := it.Close(); err != nil {
		return fmt.Errorf("close %s iterator: %w", prefix, err)
	}
	return nil
}
