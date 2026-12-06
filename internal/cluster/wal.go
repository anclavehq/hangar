package cluster

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const (
	walSeqKey       = "mwal:seq"
	walEntryPrefix  = "mwal:e:"
	walCursorPrefix = "mwal:cur:"

	WALCatchupSize = 1000
)

type WALEntry struct {
	Seq    uint64 `json:"seq"`
	Ts     int64  `json:"ts"`
	Op     string `json:"op"`
	Bucket string `json:"bucket"`
	Key    string `json:"key"`
	Value  []byte `json:"value,omitempty"`
}

var (
	walAppendMu sync.Mutex
	walHead     atomic.Uint64
)

func walEntryKey(seq uint64) []byte {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], seq)
	return append([]byte(walEntryPrefix), buf[:]...)
}

func walCursorKey(peer NodeID) []byte {
	return []byte(walCursorPrefix + string(peer))
}

func AppendWAL(op, bucket, key string, value []byte) error {
	db := database.LocalStore()
	if db == nil {
		return errors.New("database not initialized")
	}
	return appendWALWith(db, op, bucket, key, value, db.ApplyBatchSilent)
}

// appendWALWith logs an entry in the batch commit stores with the change it records, so one synced
// commit holds both: the log never misses a change that landed, nor holds one that did not.
func appendWALWith(db *database.PebbleDB, op, bucket, key string, value []byte, commit func(walOps []database.BatchOp) error) error {
	walAppendMu.Lock()
	defer walAppendMu.Unlock()

	current, err := currentWALSeq(db)
	if err != nil {
		return err
	}
	seq := current + 1
	data, err := json.Marshal(WALEntry{
		Seq:    seq,
		Ts:     time.Now().UnixMilli(),
		Op:     op,
		Bucket: bucket,
		Key:    key,
		Value:  value,
	})
	if err != nil {
		return err
	}

	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], seq)
	walOps := []database.BatchOp{
		{Key: []byte(walSeqKey), Value: buf[:]},
		{Key: walEntryKey(seq), Value: data},
	}
	if err := commit(walOps); err != nil {
		return err
	}
	walHead.Store(seq)
	return nil
}

func GetWALCursor(peer NodeID) (uint64, error) {
	db := database.LocalStore()
	if db == nil {
		return 0, errors.New("database not initialized")
	}
	data, err := db.Get(walCursorKey(peer))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return 0, nil
		}
		return 0, err
	}
	if len(data) != 8 {
		return 0, nil
	}
	return binary.BigEndian.Uint64(data), nil
}

func SetWALCursor(peer NodeID, seq uint64) error {
	db := database.LocalStore()
	if db == nil {
		return errors.New("database not initialized")
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], seq)
	return db.PutSilent(walCursorKey(peer), buf[:])
}

func ScanWAL(afterSeq uint64, limit int, fn func(*WALEntry) bool) error {
	db := database.LocalStore()
	if db == nil {
		return errors.New("database not initialized")
	}
	it, err := db.NewIteratorWithPrefix([]byte(walEntryPrefix))
	if err != nil {
		return err
	}
	defer it.Close()
	count := 0
	for it.First(); it.Valid(); it.Next() {
		var e WALEntry
		if err := json.Unmarshal(it.Value(), &e); err != nil {
			continue
		}
		if e.Seq <= afterSeq {
			continue
		}
		if !fn(&e) {
			return nil
		}
		count++
		if limit > 0 && count >= limit {
			return nil
		}
	}
	return nil
}

func PurgeOldWAL(maxAge time.Duration) (int, error) {
	db := database.LocalStore()
	if db == nil {
		return 0, errors.New("database not initialized")
	}
	cutoff := time.Now().Add(-maxAge).UnixMilli()
	it, err := db.NewIteratorWithPrefix([]byte(walEntryPrefix))
	if err != nil {
		return 0, err
	}
	var stale [][]byte
	for it.First(); it.Valid(); it.Next() {
		var e WALEntry
		if err := json.Unmarshal(it.Value(), &e); err != nil {
			continue
		}
		if e.Ts < cutoff {
			stale = append(stale, append([]byte(nil), it.Key()...))
		}
	}
	if err := it.Close(); err != nil {
		return 0, err
	}
	for _, k := range stale {
		_ = db.DeleteSilent(k)
	}
	return len(stale), nil
}

type localCatchupHandler struct{}

func (localCatchupHandler) ReplicaCatchup(afterSeq uint64, fn func(*rpc.WALEntry) bool) error {
	return ScanWAL(afterSeq, WALCatchupSize, func(e *WALEntry) bool {
		payload, _ := json.Marshal(e)
		return fn(&rpc.WALEntry{Seq: e.Seq, Ts: e.Ts, OpType: e.Op, Payload: payload})
	})
}

// catchUpFromPeer replays the metadata log of peer from where this node stopped, a page at a time
// until it reaches the end. When the log no longer holds the next entry, purged by age or lost
// with a rollback of the peer, it asks for a full metadata sync, which brings the missed records.
func (r *Runtime) catchUpFromPeer(ctx context.Context, peer NodeID) error {
	for ctx.Err() == nil {
		page, err := r.catchUpPage(ctx, peer)
		if err != nil {
			return err
		}
		if page.gap {
			log.Info().Str("peer", string(peer)).Uint64("after", page.cursor).Msg("The metadata log of a peer no longer holds every change this node missed; running a full metadata sync.")
			r.nudgeMetadataSync()
		}
		if page.received < WALCatchupSize {
			return nil
		}
	}
	return ctx.Err()
}

type walCatchUpPage struct {
	cursor   uint64
	received int
	gap      bool
}

func (r *Runtime) catchUpPage(ctx context.Context, peer NodeID) (walCatchUpPage, error) {
	cursor, err := GetWALCursor(peer)
	if err != nil {
		return walCatchUpPage{}, err
	}
	page := walCatchUpPage{cursor: cursor}

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cli, err := r.Pool.Client(cctx, peer)
	if err != nil {
		return page, err
	}
	stream, err := cli.ReplicaCatchup(cctx, &rpc.CatchupCursor{ShardId: string(peer), LastSeq: cursor})
	if err != nil {
		return page, err
	}
	defer func() { _ = stream.Close() }()

	owns := NewClusteredMetadataStore(r).owns
	lastSeq := cursor
	for {
		w, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return page, fmt.Errorf("read the metadata log of %s after seq %d: %w", peer, lastSeq, err)
		}
		page.received++

		var entry WALEntry
		if err := json.Unmarshal(w.Payload, &entry); err != nil {
			return page, fmt.Errorf("decode the metadata log entry of %s after seq %d: %w", peer, lastSeq, err)
		}
		if entry.Seq <= lastSeq {
			continue
		}
		if entry.Seq != lastSeq+1 {
			page.gap = true
		}
		if err := r.metadata.applyWALEntry(&entry, owns); err != nil {
			return page, fmt.Errorf("apply seq %d: %w", entry.Seq, err)
		}
		lastSeq = entry.Seq
	}

	if lastSeq > cursor {
		if err := SetWALCursor(peer, lastSeq); err != nil {
			return page, err
		}
	}
	return page, nil
}

func (r *Runtime) StartCatchupLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()

	prevStatus := map[NodeID]Status{}

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			view := r.Cluster.View()
			for id, ns := range view.Nodes {
				if id == r.Cluster.Self() {
					continue
				}
				prev := prevStatus[id]
				prevStatus[id] = ns.Status
				if ns.Status != StatusActive {
					continue
				}
				if prev == StatusActive {
					continue
				}
				go func(peer NodeID) {
					_ = r.catchUpFromPeer(ctx, peer)
				}(id)
			}
			if _, err := PurgeOldWAL(r.logRetention); err != nil {
				log.Warn().Err(err).Msg("Failed to purge old metadata log entries.")
			}
		}
	}
}
