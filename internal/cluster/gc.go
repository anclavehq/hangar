package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
	dbutils "github.com/anclavehq/hangar/pkg/database"
)

const (
	// gcGrace spares chunks written or reused within the last hour, as on a single node: their
	// record may not be stored yet.
	gcGrace = time.Hour

	// gcSessionLength bounds how long a node keeps a collection window open for a leader that
	// stopped answering.
	gcSessionLength = time.Hour

	gcSettingsCatchUp = time.Minute
	gcSweepPartBytes  = 1 << 20
	gcHeldBatch       = 10_000
)

var (
	errGCBusy        = errors.New("another garbage collection is running on this node")
	errGCUnknown     = errors.New("no garbage collection window with this id is open on this node")
	ErrMembersAbsent = errors.New("every member of the layout must be up")
)

// clusterGC is this node's side of a cluster garbage collection. Between Begin and the sweep, the
// node records every chunk a writer pins or reuses, so a chunk that no marked record holds yet but
// a write in flight does is kept.
type clusterGC struct {
	rt *Runtime

	mu      sync.Mutex
	id      string
	expires *time.Timer
}

func (g *clusterGC) Begin(session *rpc.GCSession) (*rpc.GCHeld, error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch g.id {
	case session.GetId():
	case "":
		storage.BeginChunkSweep()
		g.id = session.GetId()
		length := min(max(time.Until(time.UnixMilli(session.GetDeadlineMs())), 0), gcSessionLength)
		id := g.id
		g.expires = time.AfterFunc(length, func() { g.end(id) })
	default:
		return nil, errGCBusy
	}

	held := &rpc.GCHeld{}
	if g.rt.replication != nil {
		held.LogHead = g.rt.replication.selfCursor()
	}
	return held, nil
}

func (g *clusterGC) open(id string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id == "" || g.id != id {
		return errGCUnknown
	}
	return nil
}

func (g *clusterGC) Held(session *rpc.GCSession, send func(*rpc.GCHeld) error) error {
	if err := g.open(session.GetId()); err != nil {
		return err
	}
	held := storage.HeldChunks()
	for start := 0; start < len(held); start += gcHeldBatch {
		if err := send(&rpc.GCHeld{Chunks: held[start:min(start+gcHeldBatch, len(held))]}); err != nil {
			return err
		}
	}
	return nil
}

func (g *clusterGC) Sweep(id string, live []byte, held []string, dryRun bool) (*rpc.GCSweepReply, error) {
	if g.rt.backup.deletesHeld() {
		return nil, errBackupHoldsDeletes
	}
	if err := g.open(id); err != nil {
		return nil, err
	}
	defer g.end(id)

	set, err := storage.UnmarshalLiveChunkSet(live)
	if err != nil {
		return nil, fmt.Errorf("gc %s: %w", id, err)
	}
	heldSet := make(map[string]struct{}, len(held))
	for _, chunk := range held {
		heldSet[chunk] = struct{}{}
	}
	keep := func(stored string) bool {
		chunk := dbutils.ChunkIDOfKey(stored)
		_, heldChunk := heldSet[chunk]
		_, heldKey := heldSet[stored]
		return heldChunk || heldKey || set.MayContain(chunk)
	}

	if err := storage.ActiveChunkBackend().EmptyTrash(); err != nil {
		log.Warn().Err(err).Msg("Failed to empty chunk trash")
	}
	stats, err := storage.SweepChunks(context.Background(), keep, dryRun, time.Now(), gcGrace)
	if err != nil {
		return nil, fmt.Errorf("gc %s: sweep: %w", id, err)
	}
	return &rpc.GCSweepReply{Total: int64(stats.Total), Orphans: int64(stats.Orphans), Deleted: int64(stats.Deleted), FreedBytes: stats.Freed}, nil
}

func (g *clusterGC) End(session *rpc.GCSession) {
	g.end(session.GetId())
}

func (g *clusterGC) end(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if id == "" || g.id != id {
		return
	}
	g.expires.Stop()
	g.id = ""
	storage.EndChunkSweep()
}

// CollectGarbage removes the chunks no object, version or multipart part of the cluster refers
// to, on every node. It runs only with every member of the layout up: a member away may hold the
// only copy of a record that refers to a chunk.
func (r *Runtime) CollectGarbage(ctx context.Context, dryRun bool) (storage.ChunkSweepStats, error) {
	var total storage.ChunkSweepStats

	members, err := r.Cluster.membersAllUp()
	if err != nil {
		return total, fmt.Errorf("garbage collection: %w", err)
	}
	if !r.Cluster.MetadataSettled() {
		return total, errors.New("garbage collection waits until every member has handed off its metadata")
	}

	id, err := newGCID()
	if err != nil {
		return total, err
	}
	session := &rpc.GCSession{Id: id, DeadlineMs: time.Now().Add(gcSessionLength).UnixMilli()}
	defer r.endGC(members, session)

	heads, err := r.beginGC(ctx, members, session)
	if err != nil {
		return total, err
	}
	if err := r.awaitSettings(ctx, heads, gcSettingsCatchUp); err != nil {
		return total, fmt.Errorf("garbage collection: %w", err)
	}

	live := storage.NewLiveChunkSet()
	err = NewClusteredMetadataStore(r).ListRaw(metadataRecordPrefix, "", func(_, value []byte) bool {
		err = live.AddRecordRefs(value)
		return err == nil
	})
	if err != nil {
		return total, fmt.Errorf("mark live chunks: %w", err)
	}
	if err := live.AddLocalSettingsRefs(ctx); err != nil {
		return total, err
	}

	held, err := r.heldChunks(ctx, members, session)
	if err != nil {
		return total, err
	}
	encoded, err := live.MarshalBinary()
	if err != nil {
		return total, err
	}
	return r.sweepMembers(ctx, members, id, encoded, held, dryRun)
}

func newGCID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate a garbage collection id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func (r *Runtime) beginGC(ctx context.Context, members []NodeID, session *rpc.GCSession) ([]*rpc.ReplicationCursor, error) {
	var heads []*rpc.ReplicationCursor
	for _, id := range members {
		var held *rpc.GCHeld
		var err error
		if id == r.Cluster.Self() {
			held, err = r.gc.Begin(session)
		} else {
			err = r.withPeer(ctx, id, func(cli rpc.DRPCClusterClient) error {
				held, err = cli.GCBegin(ctx, session)
				return err
			})
		}
		if err != nil {
			return nil, fmt.Errorf("open the garbage collection window on %s: %w", id, err)
		}
		if held.GetLogHead() != nil {
			heads = append(heads, held.GetLogHead())
		}
	}
	return heads, nil
}

func (r *Runtime) heldChunks(ctx context.Context, members []NodeID, session *rpc.GCSession) ([]string, error) {
	var held []string
	for _, id := range members {
		collect := func(batch *rpc.GCHeld) error {
			held = append(held, batch.GetChunks()...)
			return nil
		}
		var err error
		if id == r.Cluster.Self() {
			err = r.gc.Held(session, collect)
		} else {
			err = r.withPeer(ctx, id, func(cli rpc.DRPCClusterClient) error {
				stream, err := cli.GCHeldChunks(ctx, session)
				if err != nil {
					return err
				}
				defer stream.Close()
				for {
					batch, err := stream.Recv()
					if err != nil {
						if errors.Is(err, io.EOF) {
							return nil
						}
						return err
					}
					if err := collect(batch); err != nil {
						return err
					}
				}
			})
		}
		if err != nil {
			return nil, fmt.Errorf("read the chunks held by writes on %s: %w", id, err)
		}
	}
	return held, nil
}

func (r *Runtime) sweepMembers(ctx context.Context, members []NodeID, id string, live []byte, held []string, dryRun bool) (storage.ChunkSweepStats, error) {
	type result struct {
		node  NodeID
		reply *rpc.GCSweepReply
		err   error
	}
	results := make(chan result, len(members))
	for _, node := range members {
		go func() {
			reply, err := r.sweepMember(ctx, node, id, live, held, dryRun)
			results <- result{node: node, reply: reply, err: err}
		}()
	}

	var total storage.ChunkSweepStats
	var errs []error
	for range members {
		res := <-results
		if res.err != nil {
			errs = append(errs, fmt.Errorf("sweep %s: %w", res.node, res.err))
			continue
		}
		total.Total += int(res.reply.GetTotal())
		total.Orphans += int(res.reply.GetOrphans())
		total.Deleted += int(res.reply.GetDeleted())
		total.Freed += res.reply.GetFreedBytes()
	}
	return total, errors.Join(errs...)
}

func (r *Runtime) sweepMember(ctx context.Context, node NodeID, id string, live []byte, held []string, dryRun bool) (*rpc.GCSweepReply, error) {
	if node == r.Cluster.Self() {
		return r.gc.Sweep(id, live, held, dryRun)
	}

	var reply *rpc.GCSweepReply
	err := r.withPeer(ctx, node, func(cli rpc.DRPCClusterClient) error {
		stream, err := cli.GCSweep(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = stream.Close() }()

		for start := 0; start == 0 || start < len(live); start += gcSweepPartBytes {
			part := &rpc.GCSweepPart{Id: id, DryRun: dryRun, Live: live[start:min(start+gcSweepPartBytes, len(live))]}
			if start == 0 {
				part.Held = held
			}
			if err := stream.Send(part); err != nil {
				return err
			}
		}
		reply, err = stream.CloseAndRecv()
		return err
	})
	return reply, err
}

func (r *Runtime) endGC(members []NodeID, session *rpc.GCSession) {
	for _, id := range members {
		if id == r.Cluster.Self() {
			r.gc.End(session)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), metadataRPCWait)
		err := r.withPeer(ctx, id, func(cli rpc.DRPCClusterClient) error {
			_, err := cli.GCEnd(ctx, session)
			return err
		})
		cancel()
		if err != nil {
			log.Debug().Err(err).Str("peer", string(id)).Msg("Closing the garbage collection window failed; it closes on its own.")
		}
	}
}

// membersAllUp returns the members of the layout, or an error naming one that is not up.
func (c *Cluster) membersAllUp() ([]NodeID, error) {
	members := c.memberIDs()
	if len(members) == 0 {
		return []NodeID{c.Self()}, nil
	}
	view := c.View()
	for _, id := range members {
		if id != c.Self() && view.Nodes[id].Status != StatusActive {
			return nil, fmt.Errorf("%w: %s is %s", ErrMembersAbsent, id, view.Nodes[id].Status)
		}
	}
	return members, nil
}

func (r *Runtime) withPeer(ctx context.Context, id NodeID, fn func(rpc.DRPCClusterClient) error) error {
	cli, err := r.Pool.Client(ctx, id)
	if err != nil {
		return fmt.Errorf("reach %s: %w", id, err)
	}
	return fn(cli)
}

// awaitSettings waits until this node pulled the settings each node had logged when it reported
// its log head.
func (r *Runtime) awaitSettings(ctx context.Context, heads []*rpc.ReplicationCursor, wait time.Duration) error {
	if r.replication == nil {
		return nil
	}
	deadline := time.Now().Add(wait)
	for _, head := range heads {
		if NodeID(head.GetNodeId()) == r.Cluster.Self() {
			continue
		}
		for {
			reached, err := r.settingsReached(head)
			if err != nil {
				return err
			}
			if reached {
				break
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				return fmt.Errorf("%w: %s up to %d", errSettingsBehind, head.GetNodeId(), head.GetSeq())
			}
			r.nudgeReplication()
			time.Sleep(settingsCatchUpPoll)
		}
	}
	return nil
}
