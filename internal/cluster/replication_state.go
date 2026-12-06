package cluster

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sync"

	"github.com/cockroachdb/pebble"
	"google.golang.org/protobuf/proto"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const (
	recordStatePrefix = "cst:"
	logEntryPrefix    = "rlog:"
	cursorPrefix      = "rcur:"

	replicationEpochKey = "rstate:epoch"
	replicationFloorKey = "rstate:floor"
	lastSyncKey         = "rstate:lastsync"
	cleanShutdownKey    = "rstate:clean"
	restoredKey         = "rstate:restored"

	keyStripeCount = 64
)

func recordStateKey(key []byte) []byte {
	return append([]byte(recordStatePrefix), key...)
}

func logEntryKey(seq uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte(logEntryPrefix), seq)
}

func logEntrySeq(key []byte) (uint64, bool) {
	if len(key) != len(logEntryPrefix)+8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(key[len(logEntryPrefix):]), true
}

func cursorKey(node NodeID) []byte {
	return []byte(cursorPrefix + string(node))
}

func uint64Value(v uint64) []byte {
	return binary.BigEndian.AppendUint64(nil, v)
}

func readUint64(db *database.PebbleDB, key string) (uint64, bool, error) {
	data, err := db.Get([]byte(key))
	if errors.Is(err, pebble.ErrNotFound) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read %s: %w", key, err)
	}
	if len(data) != 8 {
		return 0, false, fmt.Errorf("read %s: %d bytes, want 8", key, len(data))
	}
	return binary.BigEndian.Uint64(data), true, nil
}

func readMessage(db *database.PebbleDB, key []byte, msg proto.Message) (bool, error) {
	data, err := db.Get(key)
	if errors.Is(err, pebble.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %q: %w", key, err)
	}
	if err := proto.Unmarshal(data, msg); err != nil {
		return false, fmt.Errorf("decode %q: %w", key, err)
	}
	return true, nil
}

func readRecordState(db *database.PebbleDB, key []byte) (*rpc.RecordState, error) {
	state := &rpc.RecordState{}
	found, err := readMessage(db, recordStateKey(key), state)
	if err != nil || !found {
		return nil, err
	}
	return state, nil
}

func readCursor(db *database.PebbleDB, node NodeID) (*rpc.ReplicationCursor, error) {
	cursor := &rpc.ReplicationCursor{}
	found, err := readMessage(db, cursorKey(node), cursor)
	if err != nil {
		return nil, err
	}
	if !found {
		return &rpc.ReplicationCursor{NodeId: string(node)}, nil
	}
	return cursor, nil
}

func stateBallot(state *rpc.RecordState) ballot {
	if state == nil {
		return ballot{}
	}
	return ballot{clock: state.Clock, origin: state.Origin}
}

func entryBallot(entry *rpc.ReplicationEntry) ballot {
	return ballot{clock: entry.Clock, origin: entry.Origin}
}

// supersedes applies the replication rule: the higher ballot wins, tombstones included, and a
// record without a state predates replication and loses to any ballot.
func supersedes(incoming ballot, current *rpc.RecordState) bool {
	return incoming.newerThan(stateBallot(current))
}

func recordOps(key, value []byte, state *rpc.RecordState) ([]database.BatchOp, error) {
	record := database.BatchOp{Key: key, Value: value}
	if state.Tombstone {
		record = database.BatchOp{Key: key, Delete: true}
	}

	writes, err := stateOps(key, state)
	if err != nil {
		return nil, err
	}
	return append([]database.BatchOp{record}, writes...), nil
}

func stateOps(key []byte, state *rpc.RecordState) ([]database.BatchOp, error) {
	encoded, err := proto.Marshal(state)
	if err != nil {
		return nil, fmt.Errorf("encode state of %q: %w", key, err)
	}

	return []database.BatchOp{{Key: recordStateKey(key), Value: encoded}}, nil
}

func cursorOp(cursor *rpc.ReplicationCursor) (database.BatchOp, error) {
	encoded, err := proto.Marshal(cursor)
	if err != nil {
		return database.BatchOp{}, fmt.Errorf("encode cursor of %s: %w", cursor.NodeId, err)
	}
	return database.BatchOp{Key: cursorKey(NodeID(cursor.NodeId)), Value: encoded}, nil
}

type keyStripes [keyStripeCount]sync.Mutex

// lock serialises writers of the same keys, so the order of their ballots is the order of their
// commits. Stripes are taken in ascending order to avoid deadlocks.
func (s *keyStripes) lock(keys [][]byte) func() {
	indexes := make([]int, 0, len(keys))
	for _, key := range keys {
		h := fnv.New32a()
		_, _ = h.Write(key)
		indexes = append(indexes, int(h.Sum32()%keyStripeCount))
	}
	slices.Sort(indexes)
	indexes = slices.Compact(indexes)

	for _, i := range indexes {
		s[i].Lock()
	}
	return func() {
		for _, i := range indexes {
			s[i].Unlock()
		}
	}
}
