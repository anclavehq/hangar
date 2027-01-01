package cluster

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
	"google.golang.org/protobuf/proto"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const (
	maxEntryBytes   = 1 << 20
	maxRecordBytes  = 4<<20 - 64<<10
	maxBatchEntries = 512
	maxBatchBytes   = 2 << 20
	maxLogEntries   = 1_000_000
)

// errRecordTooLarge refuses a record that would not fit in one RPC message. Once in the log it would
// stop every peer there, and the changes after it, key revocations included, would never reach them.
var errRecordTooLarge = errors.New("record is too large to replicate")

// replicationLog is this node's ordered log of cluster-wide setting changes. Every hooked write
// of a replicated key commits, in the same batch, the record state of each key and one log
// entry, so a crash can never keep a change without its entry. Peers pull the log by sequence.
type replicationLog struct {
	db      *database.PebbleDB
	self    NodeID
	epoch   uint64
	clock   *hybridClock
	stripes keyStripes
	written func()

	// restoring holds while a store restored from a backup has not resynchronised: until then it
	// serves neither its log nor its snapshot, which would push old records back to its peers.
	restoring      atomic.Bool
	uncleanRestart bool
	onRollback     func() error

	// openedEpoch and openedSeq are the epoch and last sequence the store held when it opened.
	// Peers holding a cursor past them saw entries the store lost.
	openedEpoch uint64
	openedSeq   uint64

	afterPullOpen func()

	now       func() time.Time
	retention time.Duration

	mu       sync.Mutex
	lastSeq  uint64
	floor    uint64
	inFlight map[uint64]struct{}
	acked    map[NodeID]uint64
	closed   atomic.Bool
}

func openReplicationLog(db *database.PebbleDB, self NodeID, now func() time.Time) (*replicationLog, error) {
	l := &replicationLog{
		db:       db,
		self:     self,
		clock:    newHybridClock(now),
		now:      now,
		inFlight: map[uint64]struct{}{},
		acked:    map[NodeID]uint64{},
	}

	floor, _, err := readUint64(db, replicationFloorKey)
	if err != nil {
		return nil, err
	}
	l.floor = floor
	l.lastSeq = floor

	if err := l.loadLastEntry(); err != nil {
		return nil, err
	}

	restored, err := db.Exist([]byte(restoredKey))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", restoredKey, err)
	}
	l.restoring.Store(restored)

	clean, err := consumeCleanShutdown(db)
	if err != nil {
		return nil, err
	}

	epoch, found, err := readUint64(db, replicationEpochKey)
	if err != nil {
		return nil, err
	}
	l.openedEpoch, l.openedSeq = epoch, l.lastSeq
	if !found {
		return l, l.startEpoch()
	}
	l.epoch = epoch

	if !clean {
		l.uncleanRestart = true
		log.Warn().Msg("The previous run did not shut down cleanly: starting a new replication epoch, peers will resynchronise.")
		return l, l.startEpoch()
	}
	return l, nil
}

// consumeCleanShutdown reports whether the last run closed the log cleanly, and clears the marker
// durably: a crash that loses the clearing would also lose the entries written after it, and peers
// may have pulled them.
func consumeCleanShutdown(db *database.PebbleDB) (bool, error) {
	clean, err := db.Exist([]byte(cleanShutdownKey))
	if err != nil || !clean {
		return false, err
	}

	if err := db.DeleteSilent([]byte(cleanShutdownKey)); err != nil {
		return false, fmt.Errorf("clear the clean shutdown marker: %w", err)
	}
	if err := db.SyncWAL(); err != nil {
		return false, fmt.Errorf("clear the clean shutdown marker: %w", err)
	}
	return true, nil
}

// close records a clean shutdown. Without it, the next open starts a new epoch: the entries peers
// pulled may not have been durable, even with sync_writes on if the host lost power, and the log
// would issue their sequences again.
func (l *replicationLog) close() error {
	l.closed.Store(true)

	if err := l.db.PutSilent([]byte(cleanShutdownKey), []byte{}); err != nil {
		return fmt.Errorf("record a clean replication shutdown: %w", err)
	}
	if err := l.db.SyncWAL(); err != nil {
		return fmt.Errorf("record a clean replication shutdown: %w", err)
	}
	return nil
}

func (l *replicationLog) finishRestore() error {
	if !l.restoring.Load() {
		return nil
	}
	if err := l.db.DeleteSilent([]byte(restoredKey)); err != nil {
		return fmt.Errorf("clear the restore marker: %w", err)
	}
	l.restoring.Store(false)
	return nil
}

func (l *replicationLog) markRestored() error {
	if err := l.db.PutSilent([]byte(restoredKey), []byte{}); err != nil {
		return fmt.Errorf("mark the settings as restored: %w", err)
	}
	l.restoring.Store(true)
	return l.startEpoch()
}

func (l *replicationLog) loadLastEntry() error {
	it, err := l.db.NewIteratorWithPrefix([]byte(logEntryPrefix))
	if err != nil {
		return fmt.Errorf("open replication log: %w", err)
	}
	defer it.Close()

	if !it.Last() {
		return it.Error()
	}
	seq, ok := logEntrySeq(it.Key())
	if !ok {
		return fmt.Errorf("replication log key %q is malformed", it.Key())
	}
	entry := &rpc.ReplicationEntry{}
	if err := proto.Unmarshal(it.Value(), entry); err != nil {
		return fmt.Errorf("decode replication log entry %d: %w", seq, err)
	}
	l.lastSeq = max(l.lastSeq, seq)
	l.clock.observe(entry.Clock)
	return it.Error()
}

// ForgetReplicationEpoch makes the store at path start a new replication epoch when it next
// opens, and resynchronise from a peer before it serves. A restored store would otherwise reissue
// sequences its peers already pulled, and seed them with records deleted since the backup. Its
// object metadata is likewise checked against the other owners before it is served again.
func ForgetReplicationEpoch(path, restoreCut string) error {
	db, err := database.NewPebbleDB(path)
	if err != nil {
		return fmt.Errorf("open %s to reset its replication epoch: %w", path, err)
	}

	cut := database.BatchOp{Key: []byte(restoreCutKey), Delete: true}
	if restoreCut != "" {
		cut = database.BatchOp{Key: []byte(restoreCutKey), Value: []byte(restoreCut)}
	}
	err = db.ApplyBatchSilent([]database.BatchOp{
		{Key: []byte(replicationEpochKey), Delete: true},
		{Key: []byte(restoredKey), Value: []byte{}},
		{Key: []byte(metadataSyncedKey), Delete: true},
		{Key: []byte(metadataRestoredKey), Value: []byte{}},
		cut,
	})
	if closeErr := db.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("reset the replication epoch of %s: %w", path, err)
	}
	return nil
}

// startEpoch gives the log a fresh epoch and moves its floor to the last sequence: peers holding a
// cursor of the previous epoch resynchronise from a snapshot instead of trusting sequences this
// node may issue again.
func (l *replicationLog) startEpoch() error {
	var raw [8]byte
	epoch := uint64(0)
	for epoch == 0 {
		if _, err := rand.Read(raw[:]); err != nil {
			return fmt.Errorf("generate replication epoch: %w", err)
		}
		epoch = binary.BigEndian.Uint64(raw[:])
	}

	l.mu.Lock()
	floor := l.lastSeq
	err := l.db.ApplyBatchSilent([]database.BatchOp{
		{Key: []byte(replicationEpochKey), Value: uint64Value(epoch)},
		{Key: []byte(replicationFloorKey), Value: uint64Value(floor)},
	})
	if err == nil {
		l.epoch, l.floor = epoch, floor
	}
	l.mu.Unlock()
	if err != nil {
		return fmt.Errorf("store replication epoch: %w", err)
	}

	if err := l.db.DeleteRange(logEntryKey(0), logEntryKey(floor+1)); err != nil {
		return fmt.Errorf("drop the replication log of the previous epoch: %w", err)
	}
	return nil
}

func replicatedRecords(ops []database.BatchOp) ([]*rpc.ReplicatedRecord, [][]byte) {
	var records []*rpc.ReplicatedRecord
	var index map[string]int
	for _, op := range ops {
		if !isReplicated(op.Key) {
			continue
		}

		record := &rpc.ReplicatedRecord{Key: op.Key, Value: op.Value, Tombstone: op.Delete}
		if op.Delete {
			record.Value = nil
		}

		if index == nil {
			index = map[string]int{}
		}
		if i, seen := index[string(op.Key)]; seen {
			records[i] = record
			continue
		}
		index[string(op.Key)] = len(records)
		records = append(records, record)
	}

	keys := make([][]byte, len(records))
	for i, r := range records {
		keys[i] = r.Key
	}
	return records, keys
}

func splitEntries(records []*rpc.ReplicatedRecord) [][]*rpc.ReplicatedRecord {
	var groups [][]*rpc.ReplicatedRecord
	var current []*rpc.ReplicatedRecord
	size := 0
	for _, r := range records {
		recordSize := len(r.Key) + len(r.Value)
		if len(current) > 0 && size+recordSize > maxEntryBytes {
			groups = append(groups, current)
			current, size = nil, 0
		}
		current = append(current, r)
		size += recordSize
	}
	return append(groups, current)
}

func (l *replicationLog) Augment(ops []database.BatchOp) ([]database.BatchOp, func(error), error) {
	records, keys := replicatedRecords(ops)
	if len(records) == 0 {
		return ops, nil, nil
	}
	if l.closed.Load() {
		return nil, nil, errReplicationClosed
	}
	for _, r := range records {
		if size := len(r.Key) + len(r.Value); size > maxRecordBytes {
			return nil, nil, fmt.Errorf("%w: %.100q holds %d bytes, the limit is %d", errRecordTooLarge, r.Key, size, maxRecordBytes)
		}
	}

	unlock := l.stripes.lock(keys)
	if err := l.observeCurrent(keys); err != nil {
		unlock()
		return nil, nil, err
	}
	clock := l.clock.next()
	groups := splitEntries(records)

	l.mu.Lock()
	epoch := l.epoch
	first := l.lastSeq + 1
	l.lastSeq += uint64(len(groups))
	for i := range groups {
		l.inFlight[first+uint64(i)] = struct{}{}
	}
	l.mu.Unlock()

	finish := func(err error) {
		l.mu.Lock()
		for i := range groups {
			delete(l.inFlight, first+uint64(i))
		}
		l.mu.Unlock()
		unlock()

		if err == nil && l.written != nil {
			l.written()
		}
	}

	augmented, err := l.entryOps(ops, groups, entryPosition{epoch: epoch, first: first, clock: clock})
	if err != nil {
		finish(err)
		return nil, nil, err
	}
	return augmented, finish, nil
}

// observeCurrent moves the clock past the states this node holds for keys, so a local write always
// outranks them, even after a restart reset the clock below a write pulled from a peer ahead.
func (l *replicationLog) observeCurrent(keys [][]byte) error {
	for _, key := range keys {
		state, err := readRecordState(l.db, key)
		if err != nil {
			return err
		}
		if state != nil {
			l.clock.observe(state.Clock)
		}
	}
	return nil
}

type entryPosition struct {
	epoch uint64
	first uint64
	clock uint64
}

func (l *replicationLog) entryOps(ops []database.BatchOp, groups [][]*rpc.ReplicatedRecord, position entryPosition) ([]database.BatchOp, error) {
	extra := len(groups)
	for _, group := range groups {
		extra += 2 * len(group)
	}
	augmented := make([]database.BatchOp, len(ops), len(ops)+extra)
	copy(augmented, ops)

	for i, group := range groups {
		seq := position.first + uint64(i)
		for _, r := range group {
			state := &rpc.RecordState{Clock: position.clock, Origin: string(l.self), Epoch: position.epoch, Seq: seq, Tombstone: r.Tombstone}
			writes, err := stateOps(r.Key, state)
			if err != nil {
				return nil, err
			}
			augmented = append(augmented, writes...)
		}

		entry, err := proto.Marshal(&rpc.ReplicationEntry{Seq: seq, Clock: position.clock, Origin: string(l.self), Epoch: position.epoch, Records: group})
		if err != nil {
			return nil, fmt.Errorf("encode replication entry %d: %w", seq, err)
		}
		augmented = append(augmented, database.BatchOp{Key: logEntryKey(seq), Value: entry})
	}
	return augmented, nil
}

func (l *replicationLog) CheckRange(start, end []byte) error {
	for _, prefix := range ReplicatedPrefixes {
		upper := slices.Clone(prefix)
		upper[len(upper)-1]++
		if bytes.Compare(start, upper) < 0 && (end == nil || bytes.Compare(prefix, end) < 0) {
			return fmt.Errorf("range [%q, %q) covers replicated keys under %q, which must be deleted one by one", start, end, prefix)
		}
	}
	return nil
}

// readableSeq is the highest sequence below every entry still committing, so a puller that
// reads up to it never skips an entry that commits later with a lower sequence.
func (l *replicationLog) readableSeq() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()

	watermark := l.lastSeq
	for seq := range l.inFlight {
		watermark = min(watermark, seq-1)
	}
	return watermark
}

func (l *replicationLog) pull(req *rpc.ReplicationLogRequest) (*rpc.ReplicationLogBatch, error) {
	if err := l.restartIfAhead(req); err != nil {
		return nil, err
	}
	watermark := l.readableSeq()

	it, err := l.db.NewIteratorWithPrefix([]byte(logEntryPrefix))
	if err != nil {
		return nil, fmt.Errorf("read replication log: %w", err)
	}
	defer it.Close()
	if l.afterPullOpen != nil {
		l.afterPullOpen()
	}

	l.mu.Lock()
	floor, epoch := l.floor, l.epoch
	if req.Epoch == epoch && req.NodeId != "" {
		l.acked[NodeID(req.NodeId)] = req.AfterSeq
	}
	l.mu.Unlock()

	batch := &rpc.ReplicationLogBatch{Epoch: epoch, Floor: floor, LastSeq: watermark}
	after := req.AfterSeq
	if req.Epoch != epoch {
		after = 0
	}
	if after < floor || after >= watermark {
		return batch, nil
	}

	size := 0
	for valid := it.SeekGE(logEntryKey(after + 1)); valid; valid = it.Next() {
		seq, ok := logEntrySeq(it.Key())
		if !ok || seq > watermark {
			break
		}
		if len(batch.Entries) > 0 && (len(batch.Entries) >= maxBatchEntries || size+len(it.Value()) > maxBatchBytes) {
			break
		}
		batch.Entries = append(batch.Entries, append([]byte(nil), it.Value()...))
		size += len(it.Value())
	}
	return batch, it.Error()
}

// restartIfAhead starts a new epoch when a peer has pulled past the last sequence this node holds
// in the current one: the node lost entries it had served, after a rollback that kept the clean
// shutdown marker, such as a disk snapshot taken while it was stopped.
func (l *replicationLog) restartIfAhead(req *rpc.ReplicationLogRequest) error {
	l.mu.Lock()
	ahead := req.Epoch == l.epoch && req.AfterSeq > l.lastSeq
	l.mu.Unlock()
	if !ahead {
		return nil
	}

	if l.onRollback == nil {
		log.Warn().Str("peer", req.NodeId).Uint64("peer_seq", req.AfterSeq).Msg("A peer pulled replication entries this node no longer holds: starting a new replication epoch, peers will resynchronise.")
		return l.startEpoch()
	}
	log.Warn().Str("peer", req.NodeId).Uint64("peer_seq", req.AfterSeq).Msg("A peer pulled replication entries this node no longer holds: its disk was rolled back, checking it like a restored backup.")
	if err := l.onRollback(); err != nil {
		return err
	}
	return errReplicationRestoring
}

func (l *replicationLog) behindOpenedEpoch(epoch, seq uint64) bool {
	return epoch != 0 && epoch == l.openedEpoch && seq > l.openedSeq
}

// truncate drops the entries every layout member has pulled, and past the age and count caps
// the entries some member still lacks: that member then resynchronises from a full snapshot.
func (l *replicationLog) truncate(now time.Time, maxAge time.Duration, members []NodeID) error {
	watermark := l.readableSeq()

	l.mu.Lock()
	target := watermark
	for _, member := range members {
		if member != l.self {
			target = min(target, l.acked[member])
		}
	}
	floor, lastSeq := l.floor, l.lastSeq
	l.mu.Unlock()

	if lastSeq > maxLogEntries {
		target = max(target, lastSeq-maxLogEntries)
	}

	expired, err := l.lastEntryBefore(clockAt(now.Add(-maxAge)), floor, watermark)
	if err != nil {
		return err
	}
	target = min(max(target, expired), watermark)
	if target <= floor {
		return nil
	}

	l.mu.Lock()
	if target <= l.floor {
		l.mu.Unlock()
		return nil
	}
	if err := l.db.PutSilent([]byte(replicationFloorKey), uint64Value(target)); err != nil {
		l.mu.Unlock()
		return fmt.Errorf("store replication log floor %d: %w", target, err)
	}
	l.floor = target
	l.mu.Unlock()

	if err := l.db.DeleteRange(logEntryKey(0), logEntryKey(target+1)); err != nil {
		return fmt.Errorf("truncate replication log below %d: %w", target+1, err)
	}
	return nil
}

func (l *replicationLog) lastEntryBefore(cutoff, floor, watermark uint64) (uint64, error) {
	it, err := l.db.NewIteratorWithPrefix([]byte(logEntryPrefix))
	if err != nil {
		return 0, fmt.Errorf("read replication log: %w", err)
	}
	defer it.Close()

	last := floor
	for valid := it.SeekGE(logEntryKey(floor + 1)); valid; valid = it.Next() {
		seq, ok := logEntrySeq(it.Key())
		if !ok || seq > watermark {
			break
		}
		entry := &rpc.ReplicationEntry{}
		if err := proto.Unmarshal(it.Value(), entry); err != nil {
			return 0, fmt.Errorf("decode replication log entry %d: %w", seq, err)
		}
		if entry.Clock >= cutoff {
			break
		}
		last = seq
	}
	return last, it.Error()
}

func (l *replicationLog) selfCursor() *rpc.ReplicationCursor {
	seq := l.readableSeq()

	l.mu.Lock()
	defer l.mu.Unlock()
	return &rpc.ReplicationCursor{NodeId: string(l.self), Epoch: l.epoch, Seq: seq}
}
