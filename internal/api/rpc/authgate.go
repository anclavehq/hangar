package rpc

import (
	"context"
	"errors"
	"sync"
	"time"

	"storj.io/drpc"
	"storj.io/drpc/drpcctx"
	"storj.io/drpc/drpcerr"
)

const (
	handshakeRPC    = "/hangar.cluster.v1.Cluster/Handshake"
	challengeRPC    = "/hangar.cluster.v1.Cluster/Challenge"
	authenticateRPC = "/hangar.cluster.v1.Cluster/Authenticate"
)

const codeUnauthenticated = 16

var errUnauthenticated = drpcerr.WithCode(errors.New("cluster: rpc requires a completed handshake"), codeUnauthenticated)

var errPeerMismatch = drpcerr.WithCode(errors.New("cluster: request names a node other than the one that completed the handshake"), codeUnauthenticated)

var errFalseVersion = drpcerr.WithCode(errors.New("cluster: a node that speaks the challenge must answer one"), codeUnauthenticated)

type ConnAuth struct {
	mu            sync.Mutex
	authed        map[drpc.Transport]authedPeer
	legacyRefused bool
}

type authedPeer struct {
	nodeID string
	legacy bool
}

func NewConnAuth() *ConnAuth {
	return &ConnAuth{authed: make(map[drpc.Transport]authedPeer)}
}

func (a *ConnAuth) Mark(tr drpc.Transport, nodeID string) {
	if a == nil || tr == nil {
		return
	}

	a.mu.Lock()
	a.authed[tr] = authedPeer{nodeID: nodeID}
	a.mu.Unlock()

	liftHandshakeDeadline(tr)
}

// MarkLegacy records a peer that authenticated without a challenge. It reports false once
// RefuseLegacy ran.
func (a *ConnAuth) MarkLegacy(tr drpc.Transport, nodeID string) bool {
	if a == nil || tr == nil {
		return true
	}

	a.mu.Lock()
	refused := a.legacyRefused
	if !refused {
		a.authed[tr] = authedPeer{nodeID: nodeID, legacy: true}
	}
	a.mu.Unlock()

	if refused {
		return false
	}
	liftHandshakeDeadline(tr)
	return true
}

// RefuseLegacy closes every connection that authenticated without a challenge and accepts no new
// one: whoever replayed a captured Hello during an upgrade must not outlive it.
func (a *ConnAuth) RefuseLegacy() {
	a.mu.Lock()
	a.legacyRefused = true
	var legacy []drpc.Transport
	for tr, peer := range a.authed {
		if peer.legacy {
			legacy = append(legacy, tr)
		}
	}
	a.mu.Unlock()

	for _, tr := range legacy {
		_ = tr.Close()
	}
}

func liftHandshakeDeadline(tr drpc.Transport) {
	if conn, ok := tr.(interface{ SetDeadline(time.Time) error }); ok {
		_ = conn.SetDeadline(time.Time{})
	}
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
	peer, authed := a.authed[tr]
	a.mu.Unlock()
	if !authed || peer.nodeID != claimed {
		return errPeerMismatch
	}
	return nil
}

// checkHeartbeat refuses a heartbeat that names another node, or that claims the challenge on a
// connection that authenticated without it: only a host replaying a Hello does that, to make this
// node cut off the members still on an older release.
func (a *ConnAuth) checkHeartbeat(ctx context.Context, h *Heartbeat) error {
	if err := a.checkPeer(ctx, h.NodeId); err != nil {
		return err
	}
	if h.ProtoVersion >= MutualProtoVersion && a.isLegacy(ctx) {
		return errFalseVersion
	}
	return nil
}

func (a *ConnAuth) isLegacy(ctx context.Context) bool {
	tr, ok := drpcctx.Transport(ctx)
	if a == nil || !ok {
		return false
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	return a.authed[tr].legacy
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
	switch rpc {
	case handshakeRPC, challengeRPC, authenticateRPC:
		return g.inner.HandleRPC(stream, rpc)
	}

	tr, ok := drpcctx.Transport(stream.Context())
	if !ok || !g.auth.authorized(tr) {
		return errUnauthenticated
	}

	return g.inner.HandleRPC(stream, rpc)
}

var _ drpc.Handler = (*AuthGate)(nil)
