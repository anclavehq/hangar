package cluster

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

func isLayoutPointer(key []byte) bool {
	return bytes.Equal(key, []byte(layoutCurrentKey))
}

func layoutPointerVersion(key, value []byte, tombstone bool) uint64 {
	if !isLayoutPointer(key) || tombstone {
		return 0
	}
	version, _ := decodeLayoutPointer(value)
	return version
}

func layoutRecordVersion(key []byte) uint64 {
	if !bytes.HasPrefix(key, []byte(layoutKeyPrefix)) || len(key) != len(layoutKeyPrefix)+8 || isLayoutPointer(key) {
		return 0
	}
	return binary.BigEndian.Uint64(key[len(layoutKeyPrefix):])
}

func lockableKeys(keys [][]byte) [][]byte {
	out := make([][]byte, 0, len(keys))
	for _, key := range keys {
		if !isLayoutPointer(key) {
			out = append(out, key)
		}
	}
	return out
}

type stateOverlay map[string]*rpc.RecordState

func (o stateOverlay) current(db *database.PebbleDB, key []byte) (*rpc.RecordState, error) {
	if state, ok := o[string(key)]; ok {
		return state, nil
	}
	return readRecordState(db, key)
}

// expiredClock is the clock below which logs drop their entries. A per-object record written
// before it may have been deleted since and its tombstone purged, so a peer still serving such an
// entry is not replayed: the puller resynchronises from a snapshot instead.
func (l *replicationLog) expiredClock() uint64 {
	if l.retention <= 0 {
		return 0
	}
	return clockAt(l.now().Add(-l.retention))
}

// The layout pointer is never written here: the caller adopts the returned version through
// catchUpLayout, which keeps layout adoption monotonic.
func (l *replicationLog) applyEntries(cursor *rpc.ReplicationCursor, entries []*rpc.ReplicationEntry) (uint64, error) {
	var keys [][]byte
	for _, entry := range entries {
		for _, r := range entry.Records {
			keys = append(keys, r.Key)
		}
	}

	unlock := l.stripes.lock(lockableKeys(keys))
	defer unlock()

	var layoutVersion uint64
	var ops []database.BatchOp
	overlay := stateOverlay{}
	for _, entry := range entries {
		l.clock.observe(entry.Clock)

		for _, r := range entry.Records {
			if !isReplicated(r.Key) {
				return 0, fmt.Errorf("entry %d of %s writes %q outside the replicated prefixes", entry.Seq, entry.Origin, r.Key)
			}
			if isLayoutPointer(r.Key) {
				layoutVersion = max(layoutVersion, layoutPointerVersion(r.Key, r.Value, r.Tombstone))
				continue
			}

			current, err := overlay.current(l.db, r.Key)
			if err != nil {
				return 0, err
			}
			if !supersedes(entryBallot(entry), current) {
				continue
			}

			state := &rpc.RecordState{Clock: entry.Clock, Origin: entry.Origin, Epoch: entry.Epoch, Seq: entry.Seq, Tombstone: r.Tombstone}
			recordWrites, err := recordOps(r.Key, r.Value, state)
			if err != nil {
				return 0, err
			}
			ops = append(ops, recordWrites...)
			overlay[string(r.Key)] = state
			layoutVersion = max(layoutVersion, layoutRecordVersion(r.Key))
		}
	}

	advance, err := cursorOp(cursor)
	if err != nil {
		return 0, err
	}
	if err := l.db.ApplyBatchSilent(append(ops, advance)); err != nil {
		return 0, fmt.Errorf("apply %d entries of %s: %w", len(entries), cursor.NodeId, err)
	}
	return layoutVersion, nil
}

type reconcileItem struct {
	key      []byte
	upstream *rpc.SnapshotRecord
}

type cursorVector map[string]*rpc.ReplicationCursor

func (l *replicationLog) reconcile(items []reconcileItem) (uint64, error) {
	keys := make([][]byte, len(items))
	for i, item := range items {
		keys[i] = item.key
	}

	unlock := l.stripes.lock(lockableKeys(keys))
	defer unlock()

	var layoutVersion uint64
	var ops []database.BatchOp
	for _, item := range items {
		if isLayoutPointer(item.key) {
			layoutVersion = max(layoutVersion, layoutPointerVersion(item.key, item.upstream.Value, item.upstream.State.GetTombstone()))
			continue
		}

		writes, err := l.reconcileItem(item)
		if err != nil {
			return 0, err
		}
		if len(writes) > 0 {
			layoutVersion = max(layoutVersion, layoutRecordVersion(item.key))
		}
		ops = append(ops, writes...)
	}

	if err := l.db.ApplyBatchSilent(ops); err != nil {
		return 0, fmt.Errorf("apply %d reconciled records: %w", len(items), err)
	}
	return layoutVersion, nil
}

func (l *replicationLog) reconcileItem(item reconcileItem) ([]database.BatchOp, error) {
	upstream := item.upstream

	current, err := readRecordState(l.db, item.key)
	if err != nil {
		return nil, err
	}

	if upstream.State == nil {
		if current != nil {
			return nil, nil
		}
		exists, err := l.db.Exist(item.key)
		if err != nil || exists {
			return nil, err
		}
		return []database.BatchOp{{Key: item.key, Value: upstream.Value}}, nil
	}

	l.clock.observe(upstream.State.Clock)
	if !supersedes(stateBallot(upstream.State), current) {
		return nil, nil
	}
	return recordOps(item.key, upstream.Value, upstream.State)
}
