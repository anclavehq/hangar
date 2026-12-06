package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const reconcileBatch = 256

// resyncFrom streams the snapshot over its own connection: a pooled connection carries one stream
// at a time, and a long snapshot would hold back the chunk traffic to that peer. A peer restored
// from the cluster backup restoreCut names answers even while it is restoring itself.
func (r *Runtime) resyncFrom(ctx context.Context, peer NodeID, restoreCut string) (int, error) {
	addr := r.Cluster.NodeAddr(peer)
	if addr == "" {
		return 0, fmt.Errorf("resync from %s: %w", peer, ErrPeerUnavailable)
	}

	dialCtx, cancel := context.WithTimeout(ctx, peerDialTimeout)
	conn, _, err := Dial(dialCtx, addr, string(r.Cluster.Self()), r.Cluster.Secret(), r.Cluster.cfg.TLSClient)
	cancel()
	if err != nil {
		return 0, fmt.Errorf("dial %s for a resync: %w", peer, err)
	}
	defer func() { _ = conn.Close() }()

	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	idle := time.AfterFunc(resyncIdleTimeout, cancelStream)
	defer idle.Stop()

	request := &rpc.ReplicationSnapshotRequest{RestoreCut: restoreCut}
	stream, err := rpc.NewDRPCClusterClient(conn).ReplicationSnapshot(streamCtx, request)
	if err != nil {
		return 0, fmt.Errorf("open snapshot of %s: %w", peer, err)
	}
	defer func() { _ = stream.Close() }()

	recv := func() (*rpc.ReplicationSnapshotChunk, error) {
		chunk, err := stream.Recv()
		idle.Reset(resyncIdleTimeout)
		return chunk, err
	}
	result, err := r.replication.reconcileSnapshot(recv)
	if err != nil {
		return result.records, fmt.Errorf("resync from %s: %w", peer, err)
	}

	if err := r.replication.markSynced(r.Cluster.cfg.NowFn()); err != nil {
		return result.records, err
	}
	if err := r.catchUpLayout(ctx, result.layoutVersion, []NodeID{peer}); err != nil {
		return result.records, err
	}
	return result.records, nil
}

type snapshotResult struct {
	records       int
	layoutVersion uint64
}

func (l *replicationLog) reconcileSnapshot(recv func() (*rpc.ReplicationSnapshotChunk, error)) (snapshotResult, error) {
	first, err := recv()
	if err != nil {
		return snapshotResult{}, fmt.Errorf("read snapshot: %w", err)
	}
	vector := cursorVector{}
	for _, cursor := range first.Cursors {
		vector[cursor.NodeId] = cursor
	}
	merge := &snapshotMerge{log: l}
	if l.restoring.Load() {
		merge.sweep = newAbsenceSweep(l)
		defer merge.sweep.close()
	}

	for chunk := first; ; {
		if err := merge.add(chunk.Records); err != nil {
			return merge.result(), err
		}

		chunk, err = recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return merge.result(), fmt.Errorf("read snapshot: %w", err)
		}
	}
	if err := merge.finish(); err != nil {
		return merge.result(), err
	}
	return merge.result(), l.adoptCursors(vector)
}

type snapshotMerge struct {
	log           *replicationLog
	sweep         *absenceSweep
	pending       []reconcileItem
	layoutVersion uint64
	count         int
}

func (m *snapshotMerge) result() snapshotResult {
	return snapshotResult{records: m.count, layoutVersion: m.layoutVersion}
}

func (m *snapshotMerge) add(records []*rpc.SnapshotRecord) error {
	for _, record := range records {
		if !isReplicated(record.Key) {
			return fmt.Errorf("snapshot record %q is outside the replicated prefixes", record.Key)
		}
		if m.sweep != nil {
			if err := m.sweep.seen(record.Key); err != nil {
				return err
			}
		}
		if err := m.queue(reconcileItem{key: record.Key, upstream: record}); err != nil {
			return err
		}
		m.count++
	}
	return nil
}

func (m *snapshotMerge) finish() error {
	if err := m.flush(); err != nil {
		return err
	}
	if m.sweep != nil {
		return m.sweep.finish()
	}
	return nil
}

func (m *snapshotMerge) queue(item reconcileItem) error {
	m.pending = append(m.pending, item)
	if len(m.pending) < reconcileBatch {
		return nil
	}
	return m.flush()
}

func (m *snapshotMerge) flush() error {
	if len(m.pending) == 0 {
		return nil
	}

	version, err := m.log.reconcile(m.pending)
	if err != nil {
		return err
	}
	m.layoutVersion = max(m.layoutVersion, version)
	m.pending = m.pending[:0]
	return nil
}

// absenceSweep makes a store restored from a backup adopt the snapshot's per-object records
// exactly: a record the snapshot lacks was deleted after the backup and its tombstone purged, so
// the local copy goes. A record this node wrote since the restore stays: its peers could not pull
// it yet. Both sides list keys in the same order, which lets one pass compare them.
type absenceSweep struct {
	log   *replicationLog
	epoch uint64
	local *stateIterator
	held  bool
	ops   []database.BatchOp
}

func newAbsenceSweep(l *replicationLog) *absenceSweep {
	l.mu.Lock()
	epoch := l.epoch
	l.mu.Unlock()

	local := newStateIterator(l.db, purgeablePrefixes)
	return &absenceSweep{log: l, epoch: epoch, local: local, held: local.next()}
}

func (s *absenceSweep) writtenSinceRestore(record *rpc.SnapshotRecord) bool {
	state := record.GetState()
	return state != nil && NodeID(state.Origin) == s.log.self && state.Epoch == s.epoch
}

func (s *absenceSweep) close() {
	s.local.close()
}

// sweptBefore orders keys as snapshots list them: by prefix, then by key.
func sweptBefore(a, b []byte) bool {
	pa, pb := purgeablePrefixIndex(a), purgeablePrefixIndex(b)
	if pa != pb {
		return pa < pb
	}
	return bytes.Compare(a, b) < 0
}

func (s *absenceSweep) seen(key []byte) error {
	if purgeablePrefixIndex(key) < 0 {
		return nil
	}
	for s.held && sweptBefore(s.local.current.Key, key) {
		if err := s.drop(s.local.current); err != nil {
			return err
		}
		s.held = s.local.next()
	}
	if s.held && bytes.Equal(s.local.current.Key, key) {
		s.held = s.local.next()
	}
	return s.local.err
}

func (s *absenceSweep) finish() error {
	for s.held {
		if err := s.drop(s.local.current); err != nil {
			return err
		}
		s.held = s.local.next()
	}
	if s.local.err != nil {
		return s.local.err
	}
	return s.flush()
}

func (s *absenceSweep) drop(record *rpc.SnapshotRecord) error {
	if s.writtenSinceRestore(record) {
		return nil
	}
	s.ops = append(s.ops,
		database.BatchOp{Key: record.Key, Delete: true},
		database.BatchOp{Key: recordStateKey(record.Key), Delete: true},
	)
	if len(s.ops) < 2*reconcileBatch {
		return nil
	}
	return s.flush()
}

func (s *absenceSweep) flush() error {
	if len(s.ops) == 0 {
		return nil
	}
	if err := s.log.db.ApplyBatchSilent(s.ops); err != nil {
		return fmt.Errorf("drop %d restored records the snapshot lacks: %w", len(s.ops)/2, err)
	}
	s.ops = s.ops[:0]
	return nil
}

func (l *replicationLog) adoptCursors(vector cursorVector) error {
	var ops []database.BatchOp
	for origin, cursor := range vector {
		if NodeID(origin) == l.self {
			continue
		}

		current, err := readCursor(l.db, NodeID(origin))
		if err != nil {
			return err
		}
		if current.Epoch == cursor.Epoch && current.Seq >= cursor.Seq {
			continue
		}

		op, err := cursorOp(cursor)
		if err != nil {
			return err
		}
		ops = append(ops, op)
	}
	return l.db.ApplyBatchSilent(ops)
}

func (l *replicationLog) markSynced(now time.Time) error {
	if err := l.db.PutSilent([]byte(lastSyncKey), uint64Value(uint64(now.UnixMilli()))); err != nil {
		return fmt.Errorf("store last replication sync: %w", err)
	}
	return nil
}

func (l *replicationLog) syncedWithin(now time.Time, window time.Duration) (bool, error) {
	millis, found, err := readUint64(l.db, lastSyncKey)
	if err != nil || !found {
		return false, err
	}
	return now.Sub(time.UnixMilli(int64(millis))) <= window, nil
}
