package cluster

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/phuslu/log"
	"google.golang.org/protobuf/proto"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

const (
	DefaultLogRetention = 7 * 24 * time.Hour

	replicationPullInterval        = time.Second
	replicationMaintenanceInterval = time.Minute
	replicationRPCTimeout          = 10 * time.Second
	replicationNotifyTimeout       = 2 * time.Second
	resyncRetryMax                 = 10 * time.Second
	resyncIdleTimeout              = time.Minute
	resyncWaitReport               = time.Minute
	startupPullTimeout             = 5 * time.Second
)

var errReplicationClosed = errors.New("the cluster runtime is stopping and no longer accepts writes to cluster-wide settings")

var errUnknownReplicationPeer = errors.New("replication request from a node outside the cluster layout")

var errReplicationRestoring = errors.New("this node was restored from a backup and has not resynchronised its cluster-wide settings yet")

type replicationService struct {
	rt *Runtime
}

func (s replicationService) PullLog(req *rpc.ReplicationLogRequest) (*rpc.ReplicationLogBatch, error) {
	if s.rt.replication.restoring.Load() {
		return nil, errReplicationRestoring
	}
	if !slices.Contains(s.rt.layoutMembers(), NodeID(req.NodeId)) {
		return nil, errUnknownReplicationPeer
	}
	return s.rt.replication.pull(req)
}

func (s replicationService) Notify(*rpc.ReplicationNotice) {
	s.rt.nudgeReplication()
}

func (s replicationService) Snapshot(restoreCut string, send func(*rpc.ReplicationSnapshotChunk) error) error {
	if s.rt.replication.restoring.Load() && !s.rt.sameRestoreCut(restoreCut) {
		return errReplicationRestoring
	}
	return s.rt.replication.snapshot(send)
}

func (r *Runtime) nudgeReplication() {
	select {
	case r.replicationNudge <- struct{}{}:
	default:
	}
}

func (r *Runtime) signalReplicationWrite() {
	select {
	case r.replicationWritten <- struct{}{}:
	default:
	}
}

func (r *Runtime) layoutPeers() []NodeID {
	l := r.Cluster.Layout()
	if l == nil {
		return nil
	}

	peers := make([]NodeID, 0, len(l.Nodes))
	for _, n := range l.Nodes {
		if n.ID != r.Cluster.Self() {
			peers = append(peers, n.ID)
		}
	}
	return peers
}

func (r *Runtime) layoutMembers() []NodeID {
	return append(r.layoutPeers(), r.Cluster.Self())
}

// SyncBeforeServing runs before the S3 and admin listeners start. A node that synchronised
// within the log retention pulls what it missed from every reachable peer, without waiting for an
// unreachable one; after an unclean shutdown it first tries a full resync, the only way to learn
// back its own writes that did not survive. A node away longer, never synchronised, or restored
// from a backup, blocks until a full resync from a peer succeeds: peers may have truncated the
// log past what it missed, so only the resync can bring it up to date. A non-zero resync wait
// lets the operator serve anyway once it has passed.
func (r *Runtime) SyncBeforeServing(ctx context.Context) error {
	if r == nil || r.replication == nil {
		return nil
	}

	fresh, err := r.replication.syncedWithin(r.Cluster.cfg.NowFn(), r.logRetention)
	if err != nil {
		return err
	}
	if len(r.layoutPeers()) == 0 {
		if err := r.replication.finishRestore(); err != nil {
			return err
		}
		return r.replication.markSynced(r.Cluster.cfg.NowFn())
	}
	if rolled, walSeq := r.rolledBack(ctx); rolled && !r.replication.restoring.Load() {
		log.Warn().Msg("A peer saw this node write past what its disk holds: the disk was rolled back, checking it like a restored backup.")
		if err := r.enterRestore(walSeq); err != nil {
			return err
		}
	}
	if fresh && !r.replication.restoring.Load() {
		if r.replication.uncleanRestart && r.resyncFromAnyPeer(ctx) {
			return nil
		}
		r.pullReachablePeers(ctx)
		return nil
	}

	if r.replication.restoring.Load() {
		log.Warn().Msg("This node was restored from a backup: waiting for a full resync of cluster-wide settings from a peer before serving.")
	} else {
		log.Warn().Dur("log_retention", r.logRetention).Msg("Cluster-wide settings were not synchronised within the log retention: waiting for a full resync from a peer before serving.")
	}

	started := time.Now()
	lastReport := started
	backoff := time.Second
	for {
		if r.resyncFromAnyPeer(ctx) {
			return r.replication.finishRestore()
		}

		waited := time.Since(started)
		if r.resyncWait > 0 && waited >= r.resyncWait {
			log.Error().Dur("waited", waited).Msg("No peer could serve a full resync of cluster-wide settings within cluster.resync_wait: serving with possibly stale S3 keys, IAM records and bucket settings. Deletions this node missed may still apply here.")
			if r.replication.restoring.Load() {
				log.Warn().Msg("This node keeps its settings from its peers until a resync succeeds: they would carry records deleted since the backup.")
			}
			return nil
		}
		if time.Since(lastReport) >= resyncWaitReport {
			log.Error().Dur("waited", waited).Msg("Still not serving: cluster-wide settings are stale and no reachable peer running 0.18 or later completed a full resync. Bring a peer back, or set cluster.resync_wait to serve stale settings after that delay.")
			lastReport = time.Now()
		}

		if !sleepCtx(ctx, backoff) {
			return ctx.Err()
		}
		backoff = min(2*backoff, resyncRetryMax)
	}
}

// retryRestoreResync keeps trying the resync a restored node could not complete before serving.
// Until one succeeds, the node does not hand its settings to peers.
func (r *Runtime) retryRestoreResync(ctx context.Context) {
	if !r.replication.restoring.Load() || !r.resyncFromAnyPeer(ctx) {
		return
	}
	if err := r.replication.finishRestore(); err != nil {
		log.Warn().Err(err).Msg("Failed to clear the restore marker after a resync.")
	}
}

func (r *Runtime) pullReachablePeers(ctx context.Context) {
	for _, peer := range r.layoutPeers() {
		pullCtx, cancel := context.WithTimeout(ctx, startupPullTimeout)
		err := r.pullFrom(pullCtx, peer)
		cancel()
		if err != nil {
			log.Warn().Err(err).Str("peer", string(peer)).Msg("Could not pull cluster-wide settings from peer before serving.")
		}
	}
}

// resyncFromAnyPeer asks the live peers first. A peer restored from the same cluster backup also
// answers, but it holds the settings of the backup, which a live peer may have moved past.
func (r *Runtime) resyncFromAnyPeer(ctx context.Context) bool {
	if r.resyncFromPeers(ctx, "") {
		return true
	}
	cut := r.sentRestoreCut()
	return cut != "" && r.resyncFromPeers(ctx, cut)
}

func (r *Runtime) resyncFromPeers(ctx context.Context, restoreCut string) bool {
	for _, peer := range r.layoutPeers() {
		count, err := r.resyncFrom(ctx, peer, restoreCut)
		if err != nil {
			log.Warn().Err(err).Str("peer", string(peer)).Msg("Cluster-wide settings resync failed.")
			continue
		}
		log.Info().Int("records", count).Str("peer", string(peer)).Msg("Cluster-wide settings resynchronised from peer.")
		return true
	}
	return false
}

func (r *Runtime) RunReplication(ctx context.Context) {
	if r == nil || r.replication == nil {
		return
	}

	var notifier sync.WaitGroup
	notifier.Go(func() { r.runReplicationNotifier(ctx) })
	defer notifier.Wait()

	pull := time.NewTicker(replicationPullInterval)
	defer pull.Stop()
	maintenance := time.NewTicker(replicationMaintenanceInterval)
	defer maintenance.Stop()

	lastSynced := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.replicationNudge:
		case <-pull.C:
		case <-maintenance.C:
			r.maintainReplicationLog()
			r.retryRestoreResync(ctx)
			continue
		}

		if !r.pullRound(ctx) {
			continue
		}
		if now := r.Cluster.cfg.NowFn(); now.Sub(lastSynced) >= replicationMaintenanceInterval {
			if err := r.replication.markSynced(now); err != nil {
				log.Warn().Err(err).Msg("Failed to record the last replication sync.")
				continue
			}
			lastSynced = now
		}
	}
}

func (r *Runtime) maintainReplicationLog() {
	now := r.Cluster.cfg.NowFn()
	if err := r.replication.truncate(now, r.logRetention, r.layoutMembers()); err != nil {
		log.Warn().Err(err).Msg("Failed to truncate the replication log.")
	}
}

func (r *Runtime) pullRound(ctx context.Context) bool {
	view := r.Cluster.View()
	complete := true
	for _, peer := range r.layoutPeers() {
		if view.Nodes[peer].Status != StatusActive {
			complete = false
			continue
		}
		if err := r.pullFrom(ctx, peer); err != nil {
			complete = false
			log.Debug().Err(err).Str("peer", string(peer)).Msg("Replication log pull failed.")
		}
	}
	return complete
}

func (r *Runtime) pullFrom(ctx context.Context, peer NodeID) error {
	for {
		caughtUp, err := r.pullBatch(ctx, peer)
		if err != nil || caughtUp {
			return err
		}
	}
}

func (r *Runtime) pullBatch(ctx context.Context, peer NodeID) (bool, error) {
	cursor, err := readCursor(r.replication.db, peer)
	if err != nil {
		return false, err
	}

	pullCtx, cancel := context.WithTimeout(ctx, replicationRPCTimeout)
	defer cancel()

	cli, err := r.Pool.Client(pullCtx, peer)
	if err != nil {
		return false, err
	}
	batch, err := cli.PullReplicationLog(pullCtx, &rpc.ReplicationLogRequest{NodeId: string(r.Cluster.Self()), Epoch: cursor.Epoch, AfterSeq: cursor.Seq})
	if err != nil {
		return false, fmt.Errorf("pull replication log of %s: %w", peer, err)
	}

	outcome, err := r.replication.applyPulled(peer, cursor, batch)
	if err != nil {
		return false, err
	}
	if outcome.resync {
		_, err := r.resyncFrom(ctx, peer, r.sentRestoreCut())
		return err == nil, err
	}
	if err := r.catchUpLayout(ctx, outcome.layoutVersion, []NodeID{peer}); err != nil {
		return false, err
	}
	return outcome.caughtUp, nil
}

type pullOutcome struct {
	resync        bool
	caughtUp      bool
	layoutVersion uint64
}

// applyPulled applies a batch pulled from peer at cursor. A cursor below the peer's log floor,
// from an epoch the peer no longer runs, or behind the log retention, cannot resume from the log
// and asks for a full resync.
func (l *replicationLog) applyPulled(peer NodeID, cursor *rpc.ReplicationCursor, batch *rpc.ReplicationLogBatch) (pullOutcome, error) {
	after := cursor.Seq
	if cursor.Epoch != batch.Epoch || after > batch.LastSeq {
		after = 0
	}
	if after < batch.Floor {
		return pullOutcome{resync: true}, nil
	}

	entries, err := decodeEntries(peer, batch, after)
	if err != nil {
		return pullOutcome{}, err
	}
	if len(entries) > 0 && entries[0].Clock < l.expiredClock() {
		return pullOutcome{resync: true}, nil
	}

	next := &rpc.ReplicationCursor{NodeId: string(peer), Epoch: batch.Epoch, Seq: after}
	if len(entries) > 0 {
		next.Seq = entries[len(entries)-1].Seq
	} else if cursor.Epoch == batch.Epoch && cursor.Seq == after {
		return pullOutcome{caughtUp: true}, nil
	}

	layoutVersion, err := l.applyEntries(next, entries)
	if err != nil {
		return pullOutcome{}, err
	}
	return pullOutcome{caughtUp: next.Seq >= batch.LastSeq, layoutVersion: layoutVersion}, nil
}

func decodeEntries(peer NodeID, batch *rpc.ReplicationLogBatch, after uint64) ([]*rpc.ReplicationEntry, error) {
	entries := make([]*rpc.ReplicationEntry, 0, len(batch.Entries))
	previous := after
	for _, raw := range batch.Entries {
		entry := &rpc.ReplicationEntry{}
		if err := proto.Unmarshal(raw, entry); err != nil {
			return nil, fmt.Errorf("decode replication entry of %s: %w", peer, err)
		}
		if NodeID(entry.Origin) != peer || entry.Epoch != batch.Epoch || entry.Seq <= previous {
			return nil, fmt.Errorf("replication entry %d of %s is out of order or from another origin", entry.Seq, peer)
		}
		previous = entry.Seq
		entries = append(entries, entry)
	}
	return entries, nil
}

func (r *Runtime) runReplicationNotifier(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.replicationWritten:
		}

		view := r.Cluster.View()

		var wg sync.WaitGroup
		for _, peer := range r.layoutPeers() {
			if view.Nodes[peer].Status != StatusActive {
				continue
			}
			wg.Go(func() {
				notifyCtx, cancel := context.WithTimeout(ctx, replicationNotifyTimeout)
				defer cancel()
				cli, err := r.Pool.Client(notifyCtx, peer)
				if err != nil {
					return
				}
				_, _ = cli.NotifyReplication(notifyCtx, &rpc.ReplicationNotice{})
			})
		}
		wg.Wait()
	}
}
