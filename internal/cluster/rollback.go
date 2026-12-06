package cluster

import (
	"context"
	"encoding/binary"
	"fmt"
	"sync"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

const walSeenPrefix = "mwal:seen:"

func walSeenKey(node NodeID) []byte {
	return []byte(walSeenPrefix + string(node))
}

// walSeen keeps, for each peer, the highest metadata log sequence its heartbeats reported. A peer
// whose disk is rolled back finds out from it: its own log no longer reaches that sequence.
type walSeen struct {
	mu   sync.Mutex
	seqs map[NodeID]uint64
}

func (w *walSeen) observe(db *database.PebbleDB, node NodeID, seq uint64) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	known, err := w.load(db, node)
	if err != nil || seq <= known {
		return err
	}
	if err := db.PutSilent(walSeenKey(node), uint64Value(seq)); err != nil {
		return fmt.Errorf("record the metadata log sequence of %s: %w", node, err)
	}
	w.seqs[node] = seq
	return nil
}

func (w *walSeen) get(db *database.PebbleDB, node NodeID) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.load(db, node)
}

func (w *walSeen) load(db *database.PebbleDB, node NodeID) (uint64, error) {
	if seq, ok := w.seqs[node]; ok {
		return seq, nil
	}
	seq, _, err := readUint64(db, string(walSeenKey(node)))
	if err != nil {
		return 0, err
	}
	if w.seqs == nil {
		w.seqs = map[NodeID]uint64{}
	}
	w.seqs[node] = seq
	return seq, nil
}

func (c *Cluster) observeMetadataLogSeq(node NodeID, seq uint64) {
	db := database.LocalStore()
	if db == nil || seq == 0 {
		return
	}
	if err := c.walSeen.observe(db, node, seq); err != nil {
		log.Warn().Err(err).Str("peer", string(node)).Msg("Failed to record the metadata log sequence of a peer.")
	}
}

func (s replicationService) ObservedMarks(node string) (*rpc.ObservedMarks, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, storage.ErrDatabaseClosed
	}
	cursor, err := readCursor(db, NodeID(node))
	if err != nil {
		return nil, err
	}
	walSeq, err := s.rt.Cluster.walSeen.get(db, NodeID(node))
	if err != nil {
		return nil, err
	}
	return &rpc.ObservedMarks{LogEpoch: cursor.Epoch, LogSeq: cursor.Seq, MetadataLogSeq: walSeq}, nil
}

// rolledBack reports whether a peer saw this node write past what its disk now holds: the disk was
// rolled back, by a VM or volume snapshot for instance. Such a store may hold records deleted
// since, whose tombstones are gone, and must be checked like one restored from a backup. It also
// returns the highest metadata log sequence a peer saw, which new entries must pass.
func (r *Runtime) rolledBack(ctx context.Context) (bool, uint64) {
	db := database.LocalStore()
	if db == nil {
		return false, 0
	}
	localWAL, err := currentWALSeq(db)
	if err != nil {
		log.Warn().Err(err).Msg("Could not read the metadata log sequence to check for a rollback.")
		return false, 0
	}

	rolled, highest := false, localWAL
	for _, peer := range r.layoutPeers() {
		marks, err := r.peerMarks(ctx, peer)
		if err != nil {
			log.Warn().Err(err).Str("peer", string(peer)).Msg("Could not check with peer whether this node's disk was rolled back.")
			continue
		}
		if marks.MetadataLogSeq > localWAL {
			rolled = true
			highest = max(highest, marks.MetadataLogSeq)
		}
		if r.replication.behindOpenedEpoch(marks.LogEpoch, marks.LogSeq) {
			rolled = true
		}
	}
	return rolled, highest
}

func (r *Runtime) peerMarks(ctx context.Context, peer NodeID) (*rpc.ObservedMarks, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, startupPullTimeout)
	defer cancel()

	cli, err := r.Pool.Client(rpcCtx, peer)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", peer, err)
	}
	return cli.SeenMarks(rpcCtx, &rpc.SeenMarksRequest{NodeId: string(r.Cluster.Self())})
}

// enterRestore treats the local store as restored from a backup: settings wait for a resync from a
// peer, with the records the peer lacks swept, and object metadata is checked against the other
// owners before it is served again.
func (r *Runtime) enterRestore(walSeq uint64) error {
	db := database.LocalStore()
	if db == nil {
		return storage.ErrDatabaseClosed
	}
	if err := raiseWALSeq(db, walSeq); err != nil {
		return err
	}
	if err := db.ApplyBatchSilent([]database.BatchOp{
		{Key: []byte(metadataSyncedKey), Delete: true},
		{Key: []byte(metadataRestoredKey), Value: []byte{}},
		{Key: []byte(restoreCutKey), Delete: true},
	}); err != nil {
		return fmt.Errorf("mark the object metadata as restored: %w", err)
	}
	r.restoreCut.Store(new(string))
	r.metadata.restoring.Store(true)
	r.Cluster.metadataSynced.Store(0)
	if err := r.replication.markRestored(); err != nil {
		return err
	}
	r.nudgeMetadataSync()
	return nil
}

func currentWALSeq(db *database.PebbleDB) (uint64, error) {
	seq, _, err := readUint64(db, walSeqKey)
	return seq, err
}

// raiseWALSeq moves the metadata log past seq, so peers whose cursor reached it do not skip the
// entries this node writes next.
func raiseWALSeq(db *database.PebbleDB, seq uint64) error {
	walAppendMu.Lock()
	defer walAppendMu.Unlock()

	current, err := currentWALSeq(db)
	if err != nil || current >= seq {
		return err
	}
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], seq)
	if err := db.PutSilent([]byte(walSeqKey), buf[:]); err != nil {
		return fmt.Errorf("raise the metadata log sequence to %d: %w", seq, err)
	}
	walHead.Store(seq)
	return nil
}
