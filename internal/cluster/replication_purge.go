package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const (
	recordPurgeBatch = 512

	// recordTombstoneGrace leaves the maintenance passes time to truncate the logs past the
	// retention before a tombstone that outlived it goes.
	recordTombstoneGrace = 2 * replicationMaintenanceInterval
)

var errUnknownReplicatedKey = errors.New("key outside the replicated prefixes")

func (s replicationService) States(keys [][]byte) ([]*rpc.HeldRecord, error) {
	if s.rt.replication.restoring.Load() {
		return nil, errReplicationRestoring
	}
	return s.rt.replication.heldRecords(keys)
}

func (l *replicationLog) heldRecords(keys [][]byte) ([]*rpc.HeldRecord, error) {
	out := make([]*rpc.HeldRecord, len(keys))
	for i, key := range keys {
		if !isReplicated(key) {
			return nil, fmt.Errorf("%q: %w", key, errUnknownReplicatedKey)
		}
		state, err := readRecordState(l.db, key)
		if err != nil {
			return nil, err
		}
		present, err := l.db.Exist(key)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", key, err)
		}
		out[i] = &rpc.HeldRecord{State: state, Present: present}
	}
	return out, nil
}

type heldTombstone struct {
	key    []byte
	ballot ballot
}

// purgeRecordTombstones drops the tombstones of per-object records once they outlived the log
// retention and every other member holds them, something newer, or nothing at all. A member that
// cannot answer, or still holds an older copy, keeps every tombstone: a resync from it would
// bring the deleted record back.
func (r *Runtime) purgeRecordTombstones(ctx context.Context) (int, error) {
	if r.replication == nil || r.replication.retention <= 0 {
		return 0, nil
	}
	cutoff := clockAt(r.Cluster.cfg.NowFn().Add(-r.replication.retention - recordTombstoneGrace))

	var tombstones []heldTombstone
	for _, prefix := range purgeablePrefixes {
		found, err := r.replication.expiredTombstones(prefix, cutoff)
		if err != nil {
			return 0, err
		}
		tombstones = append(tombstones, found...)
	}

	dropped := 0
	for start := 0; start < len(tombstones); start += recordPurgeBatch {
		batch := tombstones[start:min(start+recordPurgeBatch, len(tombstones))]
		settled, err := r.settledTombstones(ctx, batch)
		if err != nil {
			return dropped, err
		}
		count, err := r.replication.dropTombstones(settled)
		dropped += count
		if err != nil {
			return dropped, err
		}
	}
	return dropped, nil
}

func (l *replicationLog) expiredTombstones(prefix []byte, cutoff uint64) ([]heldTombstone, error) {
	it, err := l.db.NewIteratorWithPrefix(recordStateKey(prefix))
	if err != nil {
		return nil, fmt.Errorf("scan states of %q: %w", prefix, err)
	}
	defer it.Close()

	var out []heldTombstone
	for it.First(); it.Valid(); it.Next() {
		state := &rpc.RecordState{}
		if err := proto.Unmarshal(it.Value(), state); err != nil {
			return nil, fmt.Errorf("decode state of %q: %w", it.Key(), err)
		}
		if state.Tombstone && state.Clock < cutoff {
			out = append(out, heldTombstone{key: bytes.Clone(it.Key()[len(recordStatePrefix):]), ballot: stateBallot(state)})
		}
	}
	return out, it.Error()
}

// settledTombstones returns the tombstones every other member answered for with this tombstone,
// a newer state, or nothing at all. None settles while a member is down.
func (r *Runtime) settledTombstones(ctx context.Context, tombstones []heldTombstone) ([]heldTombstone, error) {
	peers := r.layoutPeers()
	for _, peer := range peers {
		if r.Cluster.NodeStatus(peer) != StatusActive {
			return nil, nil
		}
	}

	keys := make([][]byte, len(tombstones))
	for i, t := range tombstones {
		keys[i] = t.key
	}

	settled := make([]bool, len(tombstones))
	for i := range settled {
		settled[i] = true
	}
	for _, peer := range peers {
		held, err := r.peerHeldRecords(ctx, peer, keys)
		if err != nil {
			return nil, err
		}
		for i, record := range held {
			settled[i] = settled[i] && tombstoneSettled(tombstones[i].ballot, record)
		}
	}

	var out []heldTombstone
	for i, t := range tombstones {
		if settled[i] {
			out = append(out, t)
		}
	}
	return out, nil
}

func tombstoneSettled(tombstone ballot, held *rpc.HeldRecord) bool {
	if held.GetState() == nil {
		return !held.GetPresent()
	}
	return !tombstone.newerThan(stateBallot(held.GetState()))
}

func (r *Runtime) peerHeldRecords(ctx context.Context, peer NodeID, keys [][]byte) ([]*rpc.HeldRecord, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, replicationRPCTimeout)
	defer cancel()

	cli, err := r.Pool.Client(rpcCtx, peer)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", peer, err)
	}
	resp, err := cli.ReplicationStates(rpcCtx, &rpc.ReplicatedKeys{Keys: keys})
	if err != nil {
		return nil, fmt.Errorf("read replication states from %s: %w", peer, err)
	}
	if len(resp.Records) != len(keys) {
		return nil, fmt.Errorf("%s answered %d states for %d keys", peer, len(resp.Records), len(keys))
	}
	return resp.Records, nil
}

func (l *replicationLog) dropTombstones(tombstones []heldTombstone) (int, error) {
	if len(tombstones) == 0 {
		return 0, nil
	}

	keys := make([][]byte, len(tombstones))
	for i, t := range tombstones {
		keys[i] = t.key
	}
	unlock := l.stripes.lock(keys)
	defer unlock()

	var ops []database.BatchOp
	for _, t := range tombstones {
		state, err := readRecordState(l.db, t.key)
		if err != nil {
			return 0, err
		}
		if state == nil || !state.Tombstone || stateBallot(state) != t.ballot {
			continue
		}
		ops = append(ops, database.BatchOp{Key: recordStateKey(t.key), Delete: true})
	}
	if len(ops) == 0 {
		return 0, nil
	}
	if err := l.db.ApplyBatchSilent(ops); err != nil {
		return 0, fmt.Errorf("drop %d record tombstones: %w", len(ops), err)
	}
	return len(ops), nil
}
