package cluster

import (
	"context"
	"errors"
	"sync"
	"time"

	"storj.io/drpc/drpcconn"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

const peerDialTimeout = 3 * time.Second

type ConnPool struct {
	dialer Dialer
	resolv func(NodeID) string

	mu    sync.Mutex
	conns map[NodeID]*drpcconn.Conn
}

func NewConnPool(dialer Dialer, resolv func(NodeID) string) *ConnPool {
	return &ConnPool{
		dialer: dialer,
		resolv: resolv,
		conns:  map[NodeID]*drpcconn.Conn{},
	}
}

func (p *ConnPool) Get(ctx context.Context, id NodeID) (*drpcconn.Conn, error) {
	if id == p.dialer.Self {
		return nil, errors.New("conn pool: refusing to dial self")
	}

	p.mu.Lock()
	if c, ok := p.conns[id]; ok {
		select {
		case <-c.Closed():
			delete(p.conns, id)
		default:
			p.mu.Unlock()
			return c, nil
		}
	}
	p.mu.Unlock()

	addr := p.resolv(id)
	if addr == "" {
		return nil, ErrPeerUnavailable
	}

	dialCtx, cancel := context.WithTimeout(ctx, peerDialTimeout)
	defer cancel()

	conn, _, err := p.dialer.Dial(dialCtx, id, addr)
	if err != nil {
		return nil, err
	}

	p.mu.Lock()
	if existing, ok := p.conns[id]; ok {
		p.mu.Unlock()
		_ = conn.Close()
		return existing, nil
	}
	p.conns[id] = conn
	p.mu.Unlock()
	return conn, nil
}

func (p *ConnPool) Client(ctx context.Context, id NodeID) (rpc.DRPCClusterClient, error) {
	conn, err := p.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return rpc.NewDRPCClusterClient(conn), nil
}

func (p *ConnPool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, c := range p.conns {
		_ = c.Close()
		delete(p.conns, id)
	}
}

func (p *ConnPool) Drop(id NodeID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.conns[id]; ok {
		_ = c.Close()
		delete(p.conns, id)
	}
}

// lostConnection reports whether a call failed because drpc closed the shared connection to cancel
// another call on it, which it still does when the connection is busy at that moment. Only calls
// that change nothing when sent twice, such as a record with the same ballot or a chunk under its
// own hash, are sent again.
func lostConnection(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) && ctx.Err() == nil
}
