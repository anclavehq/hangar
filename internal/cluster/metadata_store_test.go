package cluster

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/pebble"
	"storj.io/drpc/drpcmux"
	"storj.io/drpc/drpcserver"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
)

type metadataPeer struct {
	id   NodeID
	addr string

	mu      sync.Mutex
	records map[string]*rpc.MetadataRecord
	leases  *keyLeases
}

func startMetadataPeer(t *testing.T, id NodeID) *metadataPeer {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen %s: %v", id, err)
	}
	peer := &metadataPeer{id: id, addr: ln.Addr().String(), records: map[string]*rpc.MetadataRecord{}, leases: newKeyLeases(time.Now)}

	srv := rpc.NewServer(New(Config{NodeID: id, Listen: peer.addr, Secret: quorumTestSecret, HeartbeatMS: 60000}))
	srv.Metadata = peer

	mux := drpcmux.New()
	if err := rpc.DRPCRegisterCluster(mux, srv); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = drpcserver.New(mux).Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		_ = ln.Close()
		<-done
	})
	return peer
}

func (p *metadataPeer) LockKey(request *rpc.KeyLease) (*rpc.KeyLeaseGrant, error) {
	return p.leases.grant(request)
}

func (p *metadataPeer) UnlockKey(request *rpc.KeyLease) {
	p.leases.release(request)
}

func (p *metadataPeer) PutMetadata(record *rpc.MetadataRecord) (uint64, error) {
	if record.Lease != "" && !p.leases.live(record.Bucket, record.Key, record.Lease) {
		return 0, errKeyLeaseLost
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	current := p.records[record.Key]
	if current != nil && !recordBallot(record).newerThan(recordBallot(current)) {
		if recordBallot(current) == recordBallot(record) {
			return 0, nil
		}
		return current.Clock, nil
	}
	stored := &rpc.MetadataRecord{Bucket: record.Bucket, Key: record.Key, Metadata: record.Metadata, Clock: record.Clock, Origin: record.Origin, Tombstone: record.Tombstone, Found: true}
	p.records[record.Key] = stored
	return 0, nil
}

func (p *metadataPeer) MetadataVersion(bucket, key, _ string) (*rpc.MetadataRecord, error) {
	return p.GetMetadata(bucket, key)
}

func (p *metadataPeer) GetMetadata(bucket, key string) (*rpc.MetadataRecord, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	current, ok := p.records[key]
	if !ok {
		return &rpc.MetadataRecord{Bucket: bucket, Key: key}, nil
	}
	return &rpc.MetadataRecord{Bucket: current.Bucket, Key: current.Key, Metadata: current.Metadata, Clock: current.Clock, Origin: current.Origin, Tombstone: current.Tombstone, Found: true}, nil
}

func (p *metadataPeer) ScanMetadata(prefix, start string, fn func(*rpc.MetadataEntry) bool) error {
	p.mu.Lock()
	var entries []*rpc.MetadataEntry
	for _, r := range p.records {
		suffix := r.Bucket + "/" + r.Key
		if strings.HasPrefix(suffix, prefix) && suffix >= start {
			entries = append(entries, &rpc.MetadataEntry{Key: suffix, Metadata: r.Metadata, Clock: r.Clock, Origin: r.Origin, Tombstone: r.Tombstone})
		}
	}
	p.mu.Unlock()

	slices.SortFunc(entries, func(a, b *rpc.MetadataEntry) int { return strings.Compare(a.Key, b.Key) })
	for _, e := range entries {
		if !fn(e) {
			return nil
		}
	}
	return nil
}

func (p *metadataPeer) BucketUsage(bucket string) (*rpc.BucketUsageReply, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	reply := &rpc.BucketUsageReply{}
	for _, r := range p.records {
		if r.Bucket == bucket && !r.Tombstone {
			reply.Objects++
			reply.Bytes += int64(len(r.Metadata))
		}
	}
	return reply, nil
}

func (p *metadataPeer) holds(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.records[key]
	return ok
}

func (p *metadataPeer) value(key string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r := p.records[key]; r != nil && !r.Tombstone {
		return string(r.Metadata)
	}
	return ""
}

func (p *metadataPeer) seed(key, value string, clock uint64) {
	record := &rpc.MetadataRecord{Bucket: "b", Key: key, Metadata: []byte(value), Clock: clock, Origin: "seed"}
	if value == "" {
		record.Metadata, record.Tombstone = nil, true
	}
	_, _ = p.PutMetadata(record)
}

type metadataTestCluster struct {
	runtime *Runtime
	store   *ClusteredMetadataStore
	peers   map[NodeID]*metadataPeer
}

// startMetadataTestCluster runs one metadata peer per id. With a member named "self", the store's
// own node takes part in the layout and holds copies locally.
func startMetadataTestCluster(t *testing.T, ids ...NodeID) *metadataTestCluster {
	t.Helper()
	setupWALDB(t)

	c := New(Config{NodeID: "self", Listen: "127.0.0.1:1", Secret: quorumTestSecret, HeartbeatMS: 60000})
	tc := &metadataTestCluster{peers: map[NodeID]*metadataPeer{}}

	var layout []LayoutNode
	now := time.Now()
	c.mu.Lock()
	for _, id := range ids {
		if id == "self" {
			layout = append(layout, LayoutNode{ID: id, Addr: "127.0.0.1:1"})
			continue
		}
		peer := startMetadataPeer(t, id)
		tc.peers[id] = peer
		c.view.Nodes[id] = NodeState{ID: id, Addr: peer.addr, Status: StatusActive, LastSeen: now, MetadataSynced: 1}
		layout = append(layout, LayoutNode{ID: id, Addr: peer.addr})
	}
	c.layout = &Layout{Version: 1, Nodes: layout}
	c.layoutV = 1
	c.mu.Unlock()
	c.metadataSynced.Store(1)

	pool := NewConnPool("self", quorumTestSecret, c.NodeAddr)
	t.Cleanup(pool.Close)
	tc.runtime = &Runtime{Cluster: c, Pool: pool, metadata: newMetadataReplica(time.Now)}
	tc.store = NewClusteredMetadataStore(tc.runtime)
	return tc
}

func (tc *metadataTestCluster) setSynced(id NodeID, version uint64) {
	c := tc.store.cl
	if id == c.Self() {
		c.metadataSynced.Store(version)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.view.Nodes[id]
	state.MetadataSynced = version
	c.view.Nodes[id] = state
}

func (tc *metadataTestCluster) setStatus(id NodeID, status Status) {
	c := tc.store.cl
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.view.Nodes[id]
	state.Status = status
	c.view.Nodes[id] = state
}

func TestMetadataWriteSurvivesOneOwnerDown(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	tc.setStatus("c", StatusDown)

	if err := tc.store.PutRaw("b", "k", []byte("v1")); err != nil {
		t.Fatalf("put with one owner down: %v", err)
	}
	got, err := tc.store.GetRaw("b", "k")
	if err != nil || string(got) != "v1" {
		t.Fatalf("read = %q, %v; want v1", got, err)
	}
}

func TestMetadataWriteFailsBelowQuorum(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	tc.setStatus("b", StatusDown)
	tc.setStatus("c", StatusDown)

	err := tc.store.PutRaw("b", "k", []byte("v1"))
	if !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("put with two owners down: err=%v, want ErrDrivesUnavailable", err)
	}
	if _, err := tc.store.GetRaw("b", "k"); !errors.Is(err, storage.ErrDrivesUnavailable) {
		t.Fatalf("read with two owners down: err=%v, want ErrDrivesUnavailable", err)
	}
}

func TestMetadataReadReturnsTheNewestCopyAndRepairsTheStaleOne(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	tc.peers["a"].seed("k", "old", clockAt(time.Now().Add(-time.Minute)))

	tc.setStatus("a", StatusDown)
	if err := tc.store.PutRaw("b", "k", []byte("new")); err != nil {
		t.Fatalf("put: %v", err)
	}
	tc.setStatus("a", StatusActive)
	tc.setStatus("b", StatusDown)

	got, err := tc.store.GetRaw("b", "k")
	if err != nil || string(got) != "new" {
		t.Fatalf("read = %q, %v; want new", got, err)
	}
	waitFor(t, 5*time.Second, "stale owner a repaired", func() bool {
		return tc.peers["a"].value("k") == "new"
	})
}

func TestMetadataDeleteHidesAStaleCopy(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	if err := tc.store.PutRaw("b", "k", []byte("v1")); err != nil {
		t.Fatalf("put: %v", err)
	}

	tc.setStatus("c", StatusDown)
	previous, err := tc.store.DeleteRaw("b", "k")
	if err != nil || string(previous) != "v1" {
		t.Fatalf("delete = %q, %v; want v1", previous, err)
	}
	tc.setStatus("c", StatusActive)
	tc.setStatus("a", StatusDown)

	if _, err := tc.store.GetRaw("b", "k"); !errors.Is(err, pebble.ErrNotFound) {
		t.Fatalf("read after delete with a stale owner: err=%v, want not found", err)
	}
}

func TestMetadataWriteFromALaggingClockStillOverwrites(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	ahead := clockAt(time.Now().Add(20 * time.Second))
	for _, peer := range tc.peers {
		peer.seed("k", "earlier", ahead)
	}

	if err := tc.store.PutRaw("b", "k", []byte("later")); err != nil {
		t.Fatalf("put from a lagging clock: %v", err)
	}
	got, err := tc.store.GetRaw("b", "k")
	if err != nil || string(got) != "later" {
		t.Fatalf("read = %q, %v; want later", got, err)
	}
}
