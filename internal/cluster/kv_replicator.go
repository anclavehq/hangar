package cluster

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

var ReplicatedPrefixes = [][]byte{
	[]byte("s3key:"),
	[]byte("iamuser:"),
	[]byte("iamgroup:"),
	[]byte("iampolicy:"),
	[]byte("iamrole:"),
	[]byte("iamsession:"),
	[]byte("bucket:"),
	[]byte("encryption:"),
	[]byte("objectlock:"),
	[]byte("ssekr:"),
	[]byte("ssekms:"),
	[]byte("lifecycle:"),
	[]byte("cors:"),
	[]byte("tagging:"),
	[]byte("website:"),
	[]byte("logging:"),
	[]byte("cluster:layout:"),
	[]byte("mpu:"),
	[]byte("mpupart:"),
	[]byte("version:"),
}

func isReplicated(key []byte) bool {
	for _, p := range ReplicatedPrefixes {
		if bytes.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

const (
	kvReplicationQueueSize   = 65536
	kvReplicationTimeout     = 5 * time.Second
	kvReplicationIdleTimeout = 30 * time.Second
)

// Each peer gets one FIFO queue drained by a single worker, so ops reach a
// peer in commit order and a slow peer never blocks the database write path.
// A full queue drops the op with a warning: the full copy a node pulls when it
// starts is the repair path for records it missed.
type kvReplicator struct {
	cl   *Cluster
	pool *ConnPool

	mu      sync.Mutex
	senders map[NodeID]*kvPeerSender
}

type kvPeerSender struct {
	peer     NodeID
	queue    chan *rpc.KVOp
	running  bool
	dropping bool
	dropped  uint64
}

func newKVReplicator(cl *Cluster, pool *ConnPool) *kvReplicator {
	return &kvReplicator{cl: cl, pool: pool, senders: map[NodeID]*kvPeerSender{}}
}

func (r *kvReplicator) OnPut(key, value []byte) {
	if !isReplicated(key) {
		return
	}
	keyCopy := append([]byte(nil), key...)
	valCopy := append([]byte(nil), value...)
	r.enqueue(&rpc.KVOp{Op: "put", Key: keyCopy, Value: valCopy})
}

func (r *kvReplicator) OnDelete(key []byte) {
	if !isReplicated(key) {
		return
	}
	keyCopy := append([]byte(nil), key...)
	r.enqueue(&rpc.KVOp{Op: "del", Key: keyCopy})
}

func (r *kvReplicator) enqueue(op *rpc.KVOp) {
	view := r.cl.View()

	r.mu.Lock()
	defer r.mu.Unlock()

	for id, ns := range view.Nodes {
		if id == r.cl.Self() || ns.Status != StatusActive {
			continue
		}

		sender, ok := r.senders[id]
		if !ok {
			sender = &kvPeerSender{peer: id, queue: make(chan *rpc.KVOp, kvReplicationQueueSize)}
			r.senders[id] = sender
		}

		select {
		case sender.queue <- op:
			sender.dropping = false
		default:
			sender.dropped++
			if !sender.dropping {
				sender.dropping = true
				log.Warn().Str("peer", string(id)).Uint64("dropped", sender.dropped).Msg("Metadata replication queue is full; dropping records until the peer catches up")
			}
			continue
		}

		if !sender.running {
			sender.running = true
			go r.drain(sender)
		}
	}
}

func (r *kvReplicator) drain(sender *kvPeerSender) {
	idle := time.NewTimer(kvReplicationIdleTimeout)
	defer idle.Stop()

	for {
		select {
		case op := <-sender.queue:
			r.send(sender.peer, op)
			idle.Reset(kvReplicationIdleTimeout)
		case <-idle.C:
			r.mu.Lock()
			if len(sender.queue) == 0 {
				sender.running = false
				r.mu.Unlock()
				return
			}
			r.mu.Unlock()
			idle.Reset(kvReplicationIdleTimeout)
		}
	}
}

func (r *kvReplicator) send(peer NodeID, op *rpc.KVOp) {
	ctx, cancel := context.WithTimeout(context.Background(), kvReplicationTimeout)
	defer cancel()

	cli, err := r.pool.Client(ctx, peer)
	if err != nil {
		return
	}
	_, _ = cli.ReplicateKV(ctx, op)
}

type localKVHandler struct{}

func (localKVHandler) ReplicateKV(op *rpc.KVOp) error {
	db := database.LocalStore()
	if db == nil {
		return nil
	}
	if bytes.Equal(op.Key, []byte(layoutCurrentKey)) {
		return adoptReplicatedLayoutPointer(op)
	}
	switch op.Op {
	case "put":
		if err := db.PutSilent(op.Key, op.Value); err != nil {
			return err
		}
	case "del":
		if err := db.DeleteSilent(op.Key); err != nil {
			return err
		}
	}
	return nil
}

func adoptReplicatedLayoutPointer(op *rpc.KVOp) error {
	rt := GlobalRuntime()
	if rt == nil || op.Op != "put" {
		return nil
	}

	version, ok := decodeLayoutPointer(op.Value)
	if !ok {
		return fmt.Errorf("%w: current layout pointer of %d bytes", ErrLayoutInvalid, len(op.Value))
	}

	ctx, cancel := context.WithTimeout(rt.ctx, layoutFetchTimeout)
	defer cancel()
	return rt.catchUpLayout(ctx, version, rt.Cluster.View().AliveIDs())
}

func (localKVHandler) BulkSync(prefixes [][]byte, fn func(key, value []byte) bool) error {
	db := database.LocalStore()
	if db == nil {
		return nil
	}
	for _, p := range prefixes {
		it, err := db.NewIteratorWithPrefix(p)
		if err != nil {
			return err
		}
		for it.First(); it.Valid(); it.Next() {
			if !fn(it.Key(), it.Value()) {
				it.Close()
				return nil
			}
		}
		it.Close()
	}
	return nil
}

func (r *Runtime) PullBulkSyncFrom(ctx context.Context, peer NodeID) (int, error) {
	cli, err := r.Pool.Client(ctx, peer)
	if err != nil {
		return 0, err
	}

	prefixes := make([][]byte, len(ReplicatedPrefixes))
	for i, p := range ReplicatedPrefixes {
		prefixes[i] = append([]byte(nil), p...)
	}

	stream, err := cli.BulkSyncKV(ctx, &rpc.KVBulkRequest{Prefixes: prefixes})
	if err != nil {
		return 0, err
	}

	count := 0
	var peerLayoutVersion uint64
	db := database.LocalStore()
	for {
		entry, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return count, err
		}
		if db == nil {
			continue
		}
		if bytes.Equal(entry.Key, []byte(layoutCurrentKey)) {
			peerLayoutVersion, _ = decodeLayoutPointer(entry.Value)
			continue
		}
		if err := db.PutSilent(entry.Key, entry.Value); err != nil {
			return count, err
		}
		count++
	}

	if err := r.catchUpLayout(ctx, peerLayoutVersion, []NodeID{peer}); err != nil {
		return count, err
	}
	return count, nil
}
