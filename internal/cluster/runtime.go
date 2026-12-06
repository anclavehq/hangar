package cluster

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"
	"storj.io/drpc/drpcmux"
	"storj.io/drpc/drpcserver"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

type peerSession struct {
	addr   string
	cancel context.CancelFunc
}

type Runtime struct {
	Cluster *Cluster
	Pool    *ConnPool

	listener net.Listener
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup

	peersMu sync.Mutex
	peers   map[NodeID]*peerSession
	peerWG  sync.WaitGroup

	rebalanceMu       sync.Mutex
	rebalanceRunning  atomic.Bool
	rebalanceCount    atomic.Uint64
	rebalanceDisabled atomic.Bool

	layoutPullRunning atomic.Bool

	metadata          *metadataReplica
	usage             *usageLedger
	gc                *clusterGC
	backup            *clusterBackup
	restoreCut        atomic.Pointer[string]
	metadataSyncNudge chan struct{}

	replication        *replicationLog
	replicationNudge   chan struct{}
	replicationWritten chan struct{}
	logRetention       time.Duration
	resyncWait         time.Duration
}

func Start(ctx context.Context, cfg Config) (*Runtime, error) {
	if cfg.NodeID == "" {
		return nil, fmt.Errorf("cluster: node_id required")
	}
	if cfg.Listen == "" {
		return nil, fmt.Errorf("cluster: listen required")
	}

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return nil, fmt.Errorf("cluster: listen %s: %w", cfg.Listen, err)
	}

	if cfg.TLSServer != nil {
		ln = tls.NewListener(ln, cfg.TLSServer)
	}

	connAuth := rpc.NewConnAuth()
	ln = newAuthListener(ln, connAuth)

	cl := New(cfg)

	runCtx, cancel := context.WithCancel(ctx)

	pool := NewConnPoolTLS(cl.Self(), cl.Secret(), cl.NodeAddr, cfg.TLSClient)
	rt := &Runtime{
		Cluster:            cl,
		Pool:               pool,
		listener:           ln,
		ctx:                runCtx,
		cancel:             cancel,
		peers:              map[NodeID]*peerSession{},
		metadata:           newMetadataReplica(cl.cfg.NowFn),
		backup:             &clusterBackup{self: cl.Self()},
		metadataSyncNudge:  make(chan struct{}, 1),
		replicationNudge:   make(chan struct{}, 1),
		replicationWritten: make(chan struct{}, 1),
		logRetention:       cfg.LogRetention,
		resyncWait:         cfg.ResyncWait,
	}
	if rt.logRetention <= 0 {
		rt.logRetention = DefaultLogRetention
	}

	if db := database.LocalStore(); db != nil {
		replication, err := openReplicationLog(db, cl.Self(), cl.cfg.NowFn)
		if err != nil {
			_ = ln.Close()
			cancel()
			return nil, fmt.Errorf("cluster: open replication log: %w", err)
		}
		replication.written = rt.signalReplicationWrite
		replication.retention = rt.logRetention
		replication.onRollback = func() error { return rt.enterRestore(0) }
		rt.replication = replication
		rt.usage = &usageLedger{db: db}
	}
	if err := rt.loadMetadataState(); err != nil {
		_ = ln.Close()
		cancel()
		return nil, fmt.Errorf("cluster: load metadata state: %w", err)
	}

	srv := rpc.NewServer(cl)
	srv.Metadata = metadataService{replica: rt.metadata, sameRestoreCut: rt.sameRestoreCut}
	srv.Chunks = localChunkAdapter{}
	srv.Layout = localLayoutAdapter{}
	if rt.replication != nil {
		srv.Replication = replicationService{rt: rt}
	}
	srv.Catchup = localCatchupHandler{}
	rt.gc = &clusterGC{rt: rt}
	srv.GC = rt.gc
	srv.Backup = rt.backup
	srv.Joiner = &joinHandler{rt: rt}
	srv.Auth = connAuth

	mux := drpcmux.New()
	if err := rpc.DRPCRegisterCluster(mux, srv); err != nil {
		_ = ln.Close()
		cancel()
		return nil, fmt.Errorf("cluster: register rpc: %w", err)
	}

	dsrv := drpcserver.New(rpc.NewAuthGate(mux, connAuth))

	cl.SetLayoutCallback(func() {
		rt.reconcilePeers()
		rt.nudgeMetadataSync()
		rt.triggerEagerRebalance()
	})
	cl.SetLayoutBehindCallback(rt.onPeerLayoutAhead)

	if rt.replication != nil {
		rt.replication.db.SetHook(rt.replication)
	}

	rt.wg.Add(2)

	go func() {
		defer rt.wg.Done()
		_ = dsrv.Serve(runCtx, ln)
	}()

	go func() {
		defer rt.wg.Done()
		_ = cl.RunStalenessLoop(runCtx)
	}()

	SetGlobal(cl)
	SetGlobalRuntime(rt)

	return rt, nil
}

func (r *Runtime) Bootstrap(ctx context.Context, seeds []string) error {
	if err := r.Cluster.LoadLayout(); err != nil {
		return fmt.Errorf("load layout: %w", err)
	}

	if r.Cluster.Layout() != nil {
		r.reconcilePeers()
		return nil
	}

	if len(seeds) == 0 {
		l := &Layout{
			Version: 1,
			Nodes: []LayoutNode{
				r.selfLayoutNode(),
			},
			ECGeometries: []ECGeometry{r.Cluster.configuredGeometry()},
		}
		if err := r.Cluster.ApplyLayout(l); err != nil {
			return fmt.Errorf("auto-apply layout: %w", err)
		}
		return nil
	}

	const maxAttempts = 30
	backoff := 500 * time.Millisecond
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		for _, addr := range seeds {
			if err := r.joinViaSeed(ctx, addr); err != nil {
				lastErr = err
				continue
			}
			r.reconcilePeers()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		if backoff < 5*time.Second {
			backoff += 500 * time.Millisecond
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no seeds provided")
	}
	return fmt.Errorf("cluster: failed to join via seeds after %d attempts: %w", maxAttempts, lastErr)
}

func (r *Runtime) selfLayoutNode() LayoutNode {
	return LayoutNode{
		ID:       r.Cluster.Self(),
		Addr:     r.Cluster.cfg.Listen,
		Zone:     r.Cluster.cfg.Zone,
		Capacity: r.Cluster.cfg.Capacity,
		Tags:     append([]string(nil), r.Cluster.cfg.Tags...),
	}
}

func (r *Runtime) joinViaSeed(ctx context.Context, seedAddr string) error {
	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	conn, _, err := Dial(dialCtx, seedAddr, string(r.Cluster.Self()), r.Cluster.Secret(), r.Cluster.cfg.TLSClient)
	if err != nil {
		return fmt.Errorf("dial seed %s: %w", seedAddr, err)
	}
	defer conn.Close()

	cli := rpc.NewDRPCClusterClient(conn)
	self := r.selfLayoutNode()
	req := &rpc.JoinRequest{
		Id:       string(self.ID),
		Addr:     self.Addr,
		Zone:     self.Zone,
		Capacity: self.Capacity,
		Tags:     self.Tags,
	}
	resp, err := cli.Join(dialCtx, req)
	if err != nil {
		return fmt.Errorf("join rpc: %w", err)
	}
	if !resp.Accepted {
		return fmt.Errorf("seed refused join: %s", resp.Error)
	}

	l, err := UnmarshalLayout(resp.SignedLayout)
	if err != nil {
		return fmt.Errorf("decode layout: %w", err)
	}
	if err := l.Verify(r.Cluster.Secret()); err != nil {
		return fmt.Errorf("layout signature: %w", err)
	}
	if err := r.Cluster.AdoptLayout(l); err != nil {
		return fmt.Errorf("adopt layout: %w", err)
	}
	return nil
}

func (r *Runtime) reconcilePeers() {
	if r == nil || r.Cluster == nil {
		return
	}

	want := map[NodeID]string{}
	if l := r.Cluster.Layout(); l != nil {
		for _, n := range l.Nodes {
			if n.ID == r.Cluster.Self() {
				continue
			}
			if n.Addr == "" {
				continue
			}
			want[n.ID] = n.Addr
		}
	}

	r.peersMu.Lock()
	defer r.peersMu.Unlock()

	if r.ctx == nil || r.ctx.Err() != nil {
		return
	}

	for id, sess := range r.peers {
		wantAddr, ok := want[id]
		if !ok || wantAddr != sess.addr {
			sess.cancel()
			delete(r.peers, id)
			r.Pool.Drop(id)
		}
	}

	for id, addr := range want {
		if _, ok := r.peers[id]; ok {
			continue
		}
		ctxP, cancel := context.WithCancel(r.ctx)
		r.peers[id] = &peerSession{addr: addr, cancel: cancel}
		r.peerWG.Add(1)
		go func(id NodeID, addr string) {
			defer r.peerWG.Done()
			r.Cluster.PeerLoop(ctxP, id, addr)
		}(id, addr)
	}

	r.Cluster.ReconcileView(want, r.selfLayoutNode())
}

func (r *Runtime) Stop() {
	if r == nil {
		return
	}
	if r.cancel != nil {
		r.cancel()
	}
	if r.listener != nil {
		_ = r.listener.Close()
	}

	r.peersMu.Lock()
	for id, sess := range r.peers {
		sess.cancel()
		delete(r.peers, id)
	}
	r.peersMu.Unlock()

	r.peerWG.Wait()
	r.wg.Wait()

	if r.metadata != nil {
		if err := r.metadata.leases.close(); err != nil {
			log.Warn().Err(err).Msg("Failed to record the end of the granted key leases: the next start waits a full lease length before granting.")
		}
	}
	if r.replication != nil {
		if err := r.replication.close(); err != nil {
			log.Warn().Err(err).Msg("Failed to record a clean replication shutdown: peers will resynchronise from this node after its next start.")
		}
	}
	if r.Pool != nil {
		r.Pool.Close()
	}
	SetGlobal(nil)
	SetGlobalRuntime(nil)
}

func (r *Runtime) Addr() string {
	if r == nil || r.listener == nil {
		return ""
	}
	return r.listener.Addr().String()
}

func (r *Runtime) triggerEagerRebalance() {
	if r == nil || r.ctx == nil || r.ctx.Err() != nil {
		return
	}
	if r.rebalanceDisabled.Load() {
		return
	}
	if !r.rebalanceRunning.CompareAndSwap(false, true) {
		return
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer r.rebalanceRunning.Store(false)
		r.rebalanceMu.Lock()
		defer r.rebalanceMu.Unlock()
		r.rebalanceCount.Add(1)
		_, _ = r.RunAntiEntropy(r.ctx)
	}()
}

func (r *Runtime) RebalanceCount() uint64 {
	if r == nil {
		return 0
	}
	return r.rebalanceCount.Load()
}

func (r *Runtime) WaitEagerRebalance(timeout time.Duration) bool {
	if r == nil {
		return false
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !r.rebalanceRunning.Load() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return !r.rebalanceRunning.Load()
}

func (r *Runtime) SetEagerRebalanceEnabled(enabled bool) {
	if r == nil {
		return
	}
	r.rebalanceDisabled.Store(!enabled)
}
