package storage

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/zeebo/blake3"

	"github.com/anclavehq/hangar/internal/database"
)

const (
	liveBloomBitsPerRef  = 16
	liveBloomHashes      = 8
	liveBloomMinCapacity = 1 << 12
	liveScanCtxEvery     = 1024
)

var (
	liveChunkPrefixes  = []string{metadataPrefix, versionPrefix, mpuPartPrefix}
	liveInlinePrefixes = map[string]bool{metadataPrefix: true, versionPrefix: true}

	lastLiveChunkRefs  atomic.Int64
	lastLiveInlineRefs atomic.Int64
)

type chunkRefRecord struct {
	ChunkHashes []string `json:"chunk_hashes"`
	InlineID    string   `json:"inline_id"`
}

type bloomHash struct {
	h1 uint64
	h2 uint64
}

func mixBloomWord(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	return x ^ x>>31
}

func legacyDigestBloomHash(digest []byte) bloomHash {
	return bloomHash{
		h1: binary.LittleEndian.Uint64(digest[0:8]),
		h2: binary.LittleEndian.Uint64(digest[8:16]) | 1,
	}
}

func shortDigestBloomHash(digest []byte) bloomHash {
	h1 := binary.LittleEndian.Uint64(digest[0:8])
	h2 := mixBloomWord(binary.LittleEndian.Uint64(digest[8:16]) ^ h1)
	return bloomHash{h1: h1, h2: h2 | 1}
}

func decodeLowerHex(dst []byte, src string) bool {
	if len(src) != 2*len(dst) {
		return false
	}

	var invalid byte
	for i := range dst {
		hi, lo := lowerHexValues[src[2*i]], lowerHexValues[src[2*i+1]]
		invalid |= hi | lo
		dst[i] = hi<<4 | lo&0x0f
	}
	return invalid <= 0x0f
}

func bloomKey(name string) bloomHash {
	var legacy [chunkDigestSize]byte
	if decodeLowerHex(legacy[:], name) {
		return legacyDigestBloomHash(legacy[:])
	}

	var short [chunkChecksumLen]byte
	if decodeLowerHex(short[:], strings.TrimSuffix(name, chunkIDSuffixV3)) {
		return shortDigestBloomHash(short[:])
	}

	sum := blake3.Sum256([]byte(name))
	return legacyDigestBloomHash(sum[:])
}

type bloomLayer struct {
	bits     []uint64
	numBits  uint64
	capacity int
	added    int
}

func newBloomLayer(capacity int) *bloomLayer {
	words := (uint64(capacity)*liveBloomBitsPerRef + 63) / 64
	return &bloomLayer{bits: make([]uint64, words), numBits: words * 64, capacity: capacity}
}

func (l *bloomLayer) add(k bloomHash) {
	for i := uint64(0); i < liveBloomHashes; i++ {
		p := (k.h1 + i*k.h2) % l.numBits
		l.bits[p/64] |= 1 << (p % 64)
	}
	l.added++
}

func (l *bloomLayer) has(k bloomHash) bool {
	for i := uint64(0); i < liveBloomHashes; i++ {
		p := (k.h1 + i*k.h2) % l.numBits
		if l.bits[p/64]&(1<<(p%64)) == 0 {
			return false
		}
	}
	return true
}

type LiveChunkSet struct {
	layers []*bloomLayer
	refs   int
}

func newLiveChunkSet(expectedRefs int) *LiveChunkSet {
	return &LiveChunkSet{layers: []*bloomLayer{newBloomLayer(max(expectedRefs, liveBloomMinCapacity))}}
}

func (s *LiveChunkSet) add(name string) {
	s.addKey(bloomKey(name))
}

func (s *LiveChunkSet) addRef(ref chunkRef) {
	s.addKey(ref.bloomKey())
}

func (s *LiveChunkSet) addKey(k bloomHash) {
	layer := s.layers[len(s.layers)-1]
	if layer.added >= layer.capacity {
		layer = newBloomLayer(2 * layer.capacity)
		s.layers = append(s.layers, layer)
	}

	layer.add(k)
	s.refs++
}

func (s *LiveChunkSet) MayContain(name string) bool {
	k := bloomKey(name)
	for _, layer := range s.layers {
		if layer.has(k) {
			return true
		}
	}
	return false
}

type LiveSets struct {
	Chunks *LiveChunkSet
	inline *LiveChunkSet
	snap   *database.Snapshot
}

func (l *LiveSets) Close() {
	if l.snap != nil {
		_ = l.snap.Close()
		l.snap = nil
	}
}

func MarkLive(ctx context.Context) (*LiveSets, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}

	snap, err := db.NewSnapshot()
	if err != nil {
		return nil, fmt.Errorf("mark live refs: %w", err)
	}

	sets := &LiveSets{
		Chunks: newLiveChunkSet(int(lastLiveChunkRefs.Load())),
		inline: newLiveChunkSet(int(lastLiveInlineRefs.Load())),
		snap:   snap,
	}

	for _, prefix := range liveChunkPrefixes {
		withInline := liveInlinePrefixes[prefix]
		err := scanPrefixRecords(ctx, sets.snap, prefix, func(raw []byte) error {
			return visitRecordRefs(raw, sets.Chunks.addRef, func(id string) {
				if withInline {
					sets.inline.add(id)
				}
			})
		})
		if err != nil {
			sets.Close()
			return nil, fmt.Errorf("mark live refs: %w", err)
		}
	}

	lastLiveChunkRefs.Store(int64(sets.Chunks.refs))
	lastLiveInlineRefs.Store(int64(sets.inline.refs))
	return sets, nil
}

func BuildLiveChunkSet() (*LiveChunkSet, error) {
	sets, err := MarkLive(context.Background())
	if err != nil {
		return nil, err
	}
	defer sets.Close()

	return sets.Chunks, nil
}

func ForEachLiveChunkRef(fn func(hash string)) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	snap, err := db.NewSnapshot()
	if err != nil {
		return fmt.Errorf("walk live chunk refs: %w", err)
	}
	defer snap.Close()

	for _, prefix := range liveChunkPrefixes {
		err := scanPrefixRecords(context.Background(), snap, prefix, func(raw []byte) error {
			return visitChunkRefs(raw, func(ref chunkRef) { fn(ref.String()) })
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func scanPrefixRecords(ctx context.Context, snap *database.Snapshot, prefix string, fn func(raw []byte) error) error {
	it, err := snap.NewIteratorWithPrefix([]byte(prefix))
	if err != nil {
		return fmt.Errorf("iterate %s: %w", prefix, err)
	}

	scanned := 0
	for it.First(); it.Valid(); it.Next() {
		scanned++
		if scanned%liveScanCtxEvery == 0 && ctx.Err() != nil {
			_ = it.Close()
			return fmt.Errorf("scan %s: %w", prefix, ctx.Err())
		}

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
