package storage

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"sync/atomic"

	"github.com/anclavehq/hangar/internal/database"
)

// A degraded entry names a chunk acknowledged with pieces missing. It is written before the
// object that uses the chunk is committed, so a crash can leave an entry for a chunk nobody
// references (the healer drops it) but never an under-protected chunk nobody knows about.
const degradedPrefix = "ecdegraded:"

var degradedCount atomic.Int64

func degradedKey(id string) []byte {
	return []byte(degradedPrefix + id)
}

func encodeMissing(missing []int) []byte {
	out := make([]byte, 2*len(missing))
	for i, m := range missing {
		binary.BigEndian.PutUint16(out[2*i:], uint16(m))
	}
	return out
}

func decodeMissing(raw []byte) []int {
	out := make([]int, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		out = append(out, int(binary.BigEndian.Uint16(raw[i:])))
	}
	return out
}

func recordDegraded(chunks []*placedChunk) error {
	var ops []database.BatchOp
	for _, c := range chunks {
		if missing := c.missing(); len(missing) > 0 {
			ops = append(ops, database.BatchOp{Key: degradedKey(c.id), Value: encodeMissing(missing)})
		}
	}
	if len(ops) == 0 {
		return nil
	}

	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}
	if err := db.ApplyBatch(ops); err != nil {
		return fmt.Errorf("record %d degraded chunks: %w", len(ops), err)
	}

	degradedCount.Add(int64(len(ops)))
	return nil
}

// DegradedChunks is the last known number of chunks waiting for the healer.
func DegradedChunks() int64 {
	return max(degradedCount.Load(), 0)
}

type degradedEntry struct {
	id      string
	missing []int
}

// listDegraded returns up to limit entries whose chunk id sorts after the given one.
func listDegraded(ctx context.Context, after string, limit int) ([]degradedEntry, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}

	it, err := db.NewIteratorWithPrefix([]byte(degradedPrefix))
	if err != nil {
		return nil, fmt.Errorf("list degraded chunks: %w", err)
	}
	defer it.Close()

	valid := it.First()
	if after != "" {
		valid = it.SeekGE(degradedKey(after))
	}

	var out []degradedEntry
	for ; valid && len(out) < limit; valid = it.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := string(bytes.TrimPrefix(it.Key(), []byte(degradedPrefix)))
		if id == after {
			continue
		}
		out = append(out, degradedEntry{id: id, missing: decodeMissing(it.Value())})
	}
	return out, it.Error()
}

func countDegraded() (int64, error) {
	db := database.LocalStore()
	if db == nil {
		return 0, ErrDatabaseClosed
	}

	it, err := db.NewIteratorWithPrefix([]byte(degradedPrefix))
	if err != nil {
		return 0, fmt.Errorf("count degraded chunks: %w", err)
	}
	defer it.Close()

	var n int64
	for it.First(); it.Valid(); it.Next() {
		n++
	}
	if err := it.Error(); err != nil {
		return 0, fmt.Errorf("count degraded chunks: %w", err)
	}

	degradedCount.Store(n)
	return n, nil
}

func clearDegraded(id string) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}
	if err := db.DeleteSilent(degradedKey(id)); err != nil {
		return fmt.Errorf("clear degraded chunk %s: %w", id, err)
	}
	degradedCount.Add(-1)
	return nil
}
