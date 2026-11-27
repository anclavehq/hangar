package storage

import (
	"bytes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/zeebo/blake3"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
)

const (
	InlineMaxBytes = 128 << 10

	inlinePrefix       = "inline:"
	inlineOrphanPrefix = "inlineorphan:"
	inlineIDBytes      = 16
)

var ErrInlinePayloadNotFound = errors.New("inline payload not found")

type InlinePayload struct {
	ID   string
	Data []byte
}

type IngestedObject struct {
	ChunkIDs   []string
	ObjectHash string
	Size       int64
	Inline     *InlinePayload
}

func (o *IngestedObject) InlineID() string {
	if o.Inline == nil {
		return ""
	}
	return o.Inline.ID
}

var inlineProbePool = sync.Pool{
	New: func() any {
		b := make([]byte, InlineMaxBytes+1)
		return &b
	},
}

func InlineSupported() bool {
	return !config.ClusterEnabled() && MetadataStoreIsLocal()
}

func inlineKey(id string) []byte {
	return []byte(inlinePrefix + id)
}

func inlineOrphanKey(id string) []byte {
	return []byte(inlineOrphanPrefix + id)
}

func IngestObject(r io.Reader, enc *EncryptParams) (*IngestedObject, error) {
	return ingestObject(r, enc, blake3.New())
}

func IngestObjectWithoutHash(r io.Reader, enc *EncryptParams) (*IngestedObject, error) {
	return ingestObject(r, enc, nil)
}

func ingestObject(r io.Reader, enc *EncryptParams, hasher *blake3.Hasher) (*IngestedObject, error) {
	if !InlineSupported() {
		return ingestChunked(r, enc, hasher)
	}

	bp := inlineProbePool.Get().(*[]byte)
	defer inlineProbePool.Put(bp)

	probe := *bp
	n, err := io.ReadFull(r, probe)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, fmt.Errorf("read object body: %w", err)
	}

	if n == 0 || n > InlineMaxBytes {
		return ingestChunked(io.MultiReader(bytes.NewReader(probe[:n]), r), enc, hasher)
	}

	plain := probe[:n]
	payload, err := encodeInline(plain, enc)
	if err != nil {
		return nil, err
	}

	ingested := &IngestedObject{Size: int64(n), Inline: payload}
	if hasher != nil {
		_, _ = hasher.Write(plain)
		ingested.ObjectHash = hex.EncodeToString(hasher.Sum(nil))
	}
	return ingested, nil
}

func ingestChunked(r io.Reader, enc *EncryptParams, hasher *blake3.Hasher) (*IngestedObject, error) {
	ids, objectHash, size, err := chunkObject(r, enc, hasher)
	if err != nil {
		return nil, err
	}
	return &IngestedObject{ChunkIDs: ids, ObjectHash: objectHash, Size: size}, nil
}

func encodeInline(plain []byte, enc *EncryptParams) (*InlinePayload, error) {
	encoder, err := newChunkEncoder(enc)
	if err != nil {
		return nil, err
	}
	defer encoder.release()

	frame := make([]byte, chunkHeaderLen+len(plain))
	copy(frame[chunkHeaderLen:], plain)

	encoded, err := encoder.encodeFrame(frame, 0)
	if err != nil {
		return nil, fmt.Errorf("encode inline payload: %w", err)
	}

	id, err := newInlineID()
	if err != nil {
		return nil, err
	}
	return &InlinePayload{ID: id, Data: bytes.Clone(encoded)}, nil
}

func newInlineID() (string, error) {
	var raw [inlineIDBytes]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate inline id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func CloneInlinePayload(id string) (*InlinePayload, error) {
	data, err := loadInlinePayload(id)
	if err != nil {
		return nil, err
	}

	cloneID, err := newInlineID()
	if err != nil {
		return nil, err
	}
	return &InlinePayload{ID: cloneID, Data: data}, nil
}

func loadInlinePayload(id string) ([]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}

	data, err := db.Get(inlineKey(id))
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrInlinePayloadNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("load inline payload %s: %w", id, err)
	}
	return data, nil
}

func ViewInline(id string, fn func(plain []byte) error) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}

	found := false
	err := db.View(inlineKey(id), func(stored []byte) error {
		found = true
		return viewInlinePayload(id, stored, fn)
	})
	switch {
	case found:
		return err
	case errors.Is(err, pebble.ErrNotFound):
		return fmt.Errorf("%w: %s", ErrInlinePayloadNotFound, id)
	case err != nil:
		return fmt.Errorf("load inline payload %s: %w", id, err)
	}
	return nil
}

func viewInlinePayload(id string, stored []byte, fn func(plain []byte) error) error {
	layout, err := framedLayoutOf(stored)
	if err != nil {
		return fmt.Errorf("inline payload %s: %w", id, err)
	}

	flags, err := parseChunkHeader(layout, stored)
	if err != nil {
		return fmt.Errorf("inline payload %s: %w", id, err)
	}
	if flags&chunkFlagSealed != 0 {
		return fmt.Errorf("inline payload %s: %w: sealed payload read without key", id, ErrInvalidChunkHeader)
	}

	body := stored[chunkHeaderLen:]
	if flags&chunkFlagZstd == 0 {
		return fn(body)
	}

	plain, err := decodeZstd(body)
	if err != nil {
		return fmt.Errorf("decode inline payload %s: %w", id, err)
	}
	return fn(plain)
}

func ReadSealedInline(id string, aead cipher.AEAD, nonce []byte) ([]byte, error) {
	stored, err := loadInlinePayload(id)
	if err != nil {
		return nil, err
	}

	layout, err := framedLayoutOf(stored)
	if err != nil {
		return nil, fmt.Errorf("open sealed inline payload %s: %w", id, err)
	}

	plain, err := openFramedSealedChunk(layout, stored, aead, nonce)
	if err != nil {
		return nil, fmt.Errorf("open sealed inline payload %s: %w", id, err)
	}
	return plain, nil
}

func OpenInline(id string) (io.ReadCloser, error) {
	stored, err := loadInlinePayload(id)
	if err != nil {
		return nil, err
	}

	var reader io.ReadCloser
	err = viewInlinePayload(id, stored, func(plain []byte) error {
		reader = &memReadCloser{buf: plain}
		return nil
	})
	return reader, err
}

func OpenSealedInline(id string, aead cipher.AEAD, nonce []byte) (io.ReadCloser, error) {
	plain, err := ReadSealedInline(id, aead, nonce)
	if err != nil {
		return nil, err
	}
	return &memReadCloser{buf: plain}, nil
}

type InlineSweepStats struct {
	Total      int
	Orphans    int
	Deleted    int
	FreedBytes int64
}

type inlineRefRecord struct {
	InlineID string `json:"inline_id"`
}

func SweepOrphanInlinePayloads(dryRun bool, now time.Time, grace time.Duration) (*InlineSweepStats, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}

	snap := db.NewSnapshot()
	defer snap.Close()

	refs := 0
	if err := scanInlineRefs(snap, func(string) { refs++ }); err != nil {
		return nil, fmt.Errorf("count inline refs: %w", err)
	}

	live := newLiveChunkSet(refs)
	if err := scanInlineRefs(snap, live.add); err != nil {
		return nil, fmt.Errorf("mark inline payloads: %w", err)
	}

	orphanSince, err := loadInlineOrphanMarks(snap)
	if err != nil {
		return nil, err
	}

	it, err := snap.NewIteratorWithPrefix([]byte(inlinePrefix))
	if err != nil {
		return nil, fmt.Errorf("iterate inline payloads: %w", err)
	}
	defer it.Close()

	cutoff := now.Add(-grace)
	stats := &InlineSweepStats{}

	for it.First(); it.Valid(); it.Next() {
		stats.Total++

		id := string(it.Key()[len(inlinePrefix):])
		if live.MayContain(id) {
			delete(orphanSince, id)
			continue
		}

		stats.Orphans++
		if dryRun {
			continue
		}

		since, marked := orphanSince[id]
		delete(orphanSince, id)

		if !marked {
			if err := db.Put(inlineOrphanKey(id), []byte(strconv.FormatInt(now.UnixNano(), 10))); err != nil {
				return stats, fmt.Errorf("mark orphan inline payload %s: %w", id, err)
			}
			continue
		}
		if since.After(cutoff) {
			continue
		}

		size := int64(len(it.Value()))
		ops := []database.BatchOp{
			{Key: inlineKey(id), Delete: true},
			{Key: inlineOrphanKey(id), Delete: true},
		}
		if err := db.ApplyBatch(ops); err != nil {
			return stats, fmt.Errorf("delete orphan inline payload %s: %w", id, err)
		}
		stats.Deleted++
		stats.FreedBytes += size
	}

	if dryRun {
		return stats, nil
	}

	for id := range orphanSince {
		if err := db.Delete(inlineOrphanKey(id)); err != nil {
			return stats, fmt.Errorf("clear stale inline orphan mark %s: %w", id, err)
		}
	}

	return stats, nil
}

func loadInlineOrphanMarks(snap *database.Snapshot) (map[string]time.Time, error) {
	it, err := snap.NewIteratorWithPrefix([]byte(inlineOrphanPrefix))
	if err != nil {
		return nil, fmt.Errorf("iterate inline orphan marks: %w", err)
	}
	defer it.Close()

	marks := make(map[string]time.Time)
	for it.First(); it.Valid(); it.Next() {
		id := string(it.Key()[len(inlineOrphanPrefix):])

		nanos, err := strconv.ParseInt(string(it.Value()), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse inline orphan mark %s: %w", id, err)
		}
		marks[id] = time.Unix(0, nanos)
	}

	return marks, nil
}

func scanInlineRefs(snap *database.Snapshot, fn func(id string)) error {
	return scanRecords(snap, []string{metadataPrefix, versionPrefix}, func(raw []byte) error {
		id, err := decodeInlineRef(raw)
		if err != nil {
			return err
		}
		if id != "" {
			fn(id)
		}
		return nil
	})
}
