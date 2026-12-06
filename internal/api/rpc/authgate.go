package rpc

import (
	"context"
	"errors"
	"sync"

	"storj.io/drpc"
	"storj.io/drpc/drpcctx"
	"storj.io/drpc/drpcerr"
)

const handshakeRPC = "/hangar.cluster.v1.Cluster/Handshake"

const codeUnauthenticated = 16

var errUnauthenticated = drpcerr.WithCode(errors.New("cluster: rpc requires a completed handshake"), codeUnauthenticated)

var errPeerMismatch = drpcerr.WithCode(errors.New("cluster: request names a node other than the one that completed the handshake"), codeUnauthenticated)

type ConnAuth struct {
	mu     sync.Mutex
	authed map[drpc.Transport]string
}

func NewConnAuth() *ConnAuth {
	return &ConnAuth{authed: make(map[drpc.Transport]string)}
}

func (a *ConnAuth) Mark(tr drpc.Transport, nodeID string) {
	if a == nil || tr == nil {
		return
	}

	a.mu.Lock()
	a.authed[tr] = nodeID
	a.mu.Unlock()
}

// checkPeer refuses a request that names another node than the one the connection completed its
// handshake as, so a peer cannot heartbeat, acknowledge replication or join under another id.
func (a *ConnAuth) checkPeer(ctx context.Context, claimed string) error {
	if a == nil {
		return nil
	}
	tr, ok := drpcctx.Transport(ctx)
	if !ok {
		return errUnauthenticated
	}

	a.mu.Lock()
	nodeID, authed := a.authed[tr]
	a.mu.Unlock()
	if !authed || nodeID != claimed {
		return errPeerMismatch
	}
	return nil
}

func (a *ConnAuth) Forget(tr drpc.Transport) {
	if a == nil || tr == nil {
		return
	}

	a.mu.Lock()
	delete(a.authed, tr)
	a.mu.Unlock()
}

func (a *ConnAuth) authorized(tr drpc.Transport) bool {
	if a == nil || tr == nil {
		return false
	}

	a.mu.Lock()
	_, ok := a.authed[tr]
	a.mu.Unlock()
	return ok
}

type AuthGate struct {
	inner drpc.Handler
	auth  *ConnAuth
}

func NewAuthGate(inner drpc.Handler, auth *ConnAuth) *AuthGate {
	return &AuthGate{inner: inner, auth: auth}
}

func (g *AuthGate) HandleRPC(stream drpc.Stream, rpc string) error {
	if rpc == handshakeRPC {
		return g.inner.HandleRPC(stream, rpc)
	}

	tr, ok := drpcctx.Transport(stream.Context())
	if !ok || !g.auth.authorized(tr) {
		return errUnauthenticated
	}

	return g.inner.HandleRPC(stream, rpc)
}

var _ drpc.Handler = (*AuthGate)(nil)
