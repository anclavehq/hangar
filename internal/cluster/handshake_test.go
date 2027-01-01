package cluster

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"storj.io/drpc"
	"storj.io/drpc/drpcconn"
	"storj.io/drpc/drpcctx"
	"storj.io/drpc/drpcerr"
	"storj.io/drpc/drpcmux"
	"storj.io/drpc/drpcserver"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

// upgradingCluster has a member that has not reported its release yet.
func upgradingCluster(cfg Config) *Cluster {
	c := New(cfg)
	c.layoutV = 1
	c.layout = &Layout{Version: 1, Nodes: []LayoutNode{{ID: cfg.NodeID}, {ID: "peer"}}}
	return c
}

func serveHandler(t *testing.T, handler drpc.Handler, tlsCfg *tls.Config, auth *rpc.ConnAuth) string {
	t.Helper()

	var ln net.Listener
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if tlsCfg != nil {
		ln = tls.NewListener(ln, tlsCfg)
	}
	serveListener(t, handler, newAuthListener(ln, auth), auth)
	return addr
}

func serveListener(t *testing.T, handler drpc.Handler, ln net.Listener, auth *rpc.ConnAuth) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = drpcserver.New(rpc.NewAuthGate(handler, auth)).Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func serveCluster(t *testing.T, c *Cluster, tlsCfg *tls.Config) string {
	t.Helper()

	auth := rpc.NewConnAuth()
	c.SetLegacyRefusedCallback(auth.RefuseLegacy)
	srv := rpc.NewServer(c)
	srv.Auth = auth
	return serveHandler(t, clusterMux(t, srv), tlsCfg, auth)
}

func clusterMux(t *testing.T, srv rpc.DRPCClusterServer) *drpcmux.Mux {
	t.Helper()

	mux := drpcmux.New()
	if err := rpc.DRPCRegisterCluster(mux, srv); err != nil {
		t.Fatalf("register: %v", err)
	}
	return mux
}

func handshakeContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func rawClient(t *testing.T, addr string) rpc.DRPCClusterClient {
	t.Helper()

	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn := newPeerConn(nc)
	t.Cleanup(func() { _ = conn.Close() })
	return rpc.NewDRPCClusterClient(conn)
}

func TestHandshake(t *testing.T) {
	current, previous, other := testSecret(0x01), testSecret(0x02), testSecret(0x03)

	cases := []struct {
		name     string
		acceptor Config
		dialer   Dialer
		peer     NodeID
		wantErr  error
	}{
		{name: "known peer", acceptor: Config{NodeID: "b", Secret: current}, dialer: Dialer{Self: "a", Secret: current}, peer: "b"},
		{name: "seed known by address only", acceptor: Config{NodeID: "b", Secret: current}, dialer: Dialer{Self: "a", Secret: current}},
		{name: "acceptor ahead in the rotation", acceptor: Config{NodeID: "b", Secret: current, PreviousSecret: previous}, dialer: Dialer{Self: "a", Secret: previous, PreviousSecret: current}, peer: "b"},
		{name: "dialer ahead in the rotation", acceptor: Config{NodeID: "b", Secret: previous, PreviousSecret: current}, dialer: Dialer{Self: "a", Secret: current, PreviousSecret: previous}, peer: "b"},
		{name: "acceptor without the secret", acceptor: Config{NodeID: "b", Secret: other}, dialer: Dialer{Self: "a", Secret: current}, peer: "b", wantErr: ErrAuthFailed},
		{name: "another node at the address", acceptor: Config{NodeID: "c", Secret: current}, dialer: Dialer{Self: "a", Secret: current}, peer: "b", wantErr: ErrUnexpectedPeer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr := serveCluster(t, New(tc.acceptor), nil)

			conn, _, err := tc.dialer.Dial(handshakeContext(t), tc.peer, addr)
			if conn != nil {
				defer conn.Close()
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr != nil {
				return
			}
			if _, err := rpc.NewDRPCClusterClient(conn).HasChunk(handshakeContext(t), &rpc.ChunkRef{Hash: "h"}); rpcRefused(err) {
				t.Fatalf("call after the handshake: %v", err)
			}
		})
	}
}

func rpcRefused(err error) bool {
	return drpcerr.Code(err) == codeUnauthenticated
}

func TestHandshakeRefusesADialerWithoutTheSecret(t *testing.T) {
	addr := serveCluster(t, New(Config{NodeID: "b", Secret: testSecret(0x01)}), nil)
	ctx := handshakeContext(t)
	nonce, err := newHandshakeNonce()
	if err != nil {
		t.Fatal(err)
	}
	challenge := &rpc.ChallengeRequest{NodeId: "a", Nonce: nonce, ProtoVersion: ProtoVersion, MinProtoVersion: MinProtoVersion}

	cases := []struct {
		name  string
		proof func(reply *rpc.ChallengeReply) []byte
	}{
		{name: "no proof", proof: func(*rpc.ChallengeReply) []byte { return nil }},
		{name: "proof of the acceptor sent back", proof: func(reply *rpc.ChallengeReply) []byte { return reply.Proof }},
		{name: "proof under another secret", proof: func(reply *rpc.ChallengeReply) []byte {
			proof, err := handshakeTranscript{challenge: challenge, reply: reply}.proof(roleDialer, testSecret(0x09))
			if err != nil {
				t.Fatal(err)
			}
			return proof
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := rawClient(t, addr)
			reply, err := client.Challenge(ctx, challenge)
			if err != nil {
				t.Fatalf("challenge: %v", err)
			}
			if _, err := client.Authenticate(ctx, &rpc.AuthenticateRequest{Proof: tc.proof(reply)}); err == nil {
				t.Fatal("proof accepted")
			}
			if _, err := client.HasChunk(ctx, &rpc.ChunkRef{Hash: "h"}); !rpcRefused(err) {
				t.Fatalf("call without a handshake: %v", err)
			}
		})
	}
}

func TestHandshakeProofServesOneConnectionOnce(t *testing.T) {
	secret := testSecret(0x01)
	first := serveCluster(t, New(Config{NodeID: "b", Secret: secret}), nil)
	second := serveCluster(t, New(Config{NodeID: "c", Secret: secret}), nil)
	ctx := handshakeContext(t)
	nonce, err := newHandshakeNonce()
	if err != nil {
		t.Fatal(err)
	}
	challenge := &rpc.ChallengeRequest{NodeId: "a", Nonce: nonce, ProtoVersion: ProtoVersion, MinProtoVersion: MinProtoVersion}

	client := rawClient(t, first)
	reply, err := client.Challenge(ctx, challenge)
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}
	proof, err := handshakeTranscript{challenge: challenge, reply: reply}.proof(roleDialer, secret)
	if err != nil {
		t.Fatal(err)
	}
	captured := &rpc.AuthenticateRequest{Proof: proof}
	if _, err := client.Authenticate(ctx, captured); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if _, err := client.Authenticate(ctx, captured); err == nil {
		t.Fatal("proof accepted twice on a connection")
	}

	for name, addr := range map[string]string{"same node": first, "another node": second} {
		t.Run(name, func(t *testing.T) {
			replayer := rawClient(t, addr)
			if _, err := replayer.Challenge(ctx, challenge); err != nil {
				t.Fatalf("challenge: %v", err)
			}
			if _, err := replayer.Authenticate(ctx, captured); err == nil {
				t.Fatal("captured proof accepted")
			}
		})
	}
}

func TestLegacyHelloIsRefusedOnceEveryNodeSpeaksTheChallenge(t *testing.T) {
	secret := testSecret(0x01)
	hello := func(t *testing.T, from string) *rpc.Hello {
		t.Helper()
		h, err := BuildHello(from, secret)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}

	t.Run("upgrade in progress", func(t *testing.T) {
		c := upgradingCluster(Config{NodeID: "b", Secret: secret})
		if err := c.VerifyHello(hello(t, "peer"), time.Now()); err != nil {
			t.Fatalf("older release refused during an upgrade: %v", err)
		}
		if err := c.VerifyHello(hello(t, "b"), time.Now()); !errors.Is(err, ErrAuthFailed) {
			t.Fatalf("Hello naming the node it reaches: %v", err)
		}
	})

	t.Run("every node upgraded", func(t *testing.T) {
		c := upgradingCluster(Config{NodeID: "b", Secret: secret})
		c.OnHeartbeat(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion})
		if err := c.VerifyHello(hello(t, "peer"), time.Now()); !errors.Is(err, ErrLegacyHandshake) {
			t.Fatalf("captured Hello: %v", err)
		}
	})

	t.Run("after a restart", func(t *testing.T) {
		loadTestServerConfig(t)
		before := upgradingCluster(Config{NodeID: "b", Secret: secret})
		before.OnHeartbeat(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion})

		restarted := upgradingCluster(Config{NodeID: "b", Secret: secret})
		if err := restarted.loadLegacyRefused(database.LocalStore()); err != nil {
			t.Fatal(err)
		}
		if err := restarted.VerifyHello(hello(t, "peer"), time.Now()); !errors.Is(err, ErrLegacyHandshake) {
			t.Fatalf("captured Hello: %v", err)
		}
	})
}

func dialLegacy(t *testing.T, addr, nodeID string, secret []byte) *drpcconn.Conn {
	t.Helper()

	nc, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn := newPeerConn(nc)
	t.Cleanup(func() { _ = conn.Close() })

	hello, err := BuildHello(nodeID, secret)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := rpc.NewDRPCClusterClient(conn).Handshake(handshakeContext(t), hello)
	if err != nil || !ack.Accepted {
		t.Fatalf("legacy handshake: %v, %v", ack, err)
	}
	return conn
}

func TestLegacyConnectionClosesWhenTheUpgradeEnds(t *testing.T) {
	secret := testSecret(0x01)
	c := upgradingCluster(Config{NodeID: "b", Secret: secret})
	addr := serveCluster(t, c, nil)
	ctx := handshakeContext(t)

	conn := dialLegacy(t, addr, "peer", secret)

	c.OnHeartbeat(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion})
	select {
	case <-conn.Closed():
	case <-ctx.Done():
		t.Fatal("connection authenticated by a replayable Hello is still open")
	}
}

// legacyHost answers like a release before the challenge, or like a host posing as one.
type legacyHost struct {
	rpc.DRPCClusterUnimplementedServer
	auth   *rpc.ConnAuth
	hellos chan *rpc.Hello
}

func newLegacyHost() legacyHost {
	return legacyHost{auth: rpc.NewConnAuth(), hellos: make(chan *rpc.Hello, 1)}
}

func (h *legacyHost) Handshake(ctx context.Context, hello *rpc.Hello) (*rpc.HelloAck, error) {
	h.hellos <- hello
	if tr, ok := drpcctx.Transport(ctx); ok {
		h.auth.MarkLegacy(tr, hello.NodeId)
	}
	return &rpc.HelloAck{Accepted: true, ProtoVersion: 2, MinProtoVersion: 2}, nil
}

func TestDialerSendsALegacyHelloOnlyDuringAnUpgrade(t *testing.T) {
	cases := []struct {
		name      string
		upgrading bool
	}{
		{name: "upgrade in progress", upgrading: true},
		{name: "every node upgraded"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := upgradingCluster(Config{NodeID: "a", Secret: testSecret(0x01)})
			if !tc.upgrading {
				c.OnHeartbeat(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion})
			}
			host := newLegacyHost()
			addr := serveHandler(t, clusterMux(t, &host), nil, host.auth)

			conn, _, err := c.dialer().Dial(handshakeContext(t), "peer", addr)
			if conn != nil {
				defer conn.Close()
			}
			if connected := err == nil; connected != tc.upgrading {
				t.Fatalf("connected = %v, err = %v", connected, err)
			}
			if sent := len(host.hellos) == 1; sent != tc.upgrading {
				t.Fatalf("legacy Hello sent = %v", sent)
			}
		})
	}
}

func TestLegacyReplayIsRefusedForAsLongAsTheHelloIsValid(t *testing.T) {
	secret := testSecret(0x01)
	c := upgradingCluster(Config{NodeID: "b", Secret: secret})
	hello, err := BuildHello("peer", secret)
	if err != nil {
		t.Fatal(err)
	}

	sent := time.UnixMilli(hello.Ts)
	if err := c.VerifyHello(hello, sent.Add(-HandshakeWindow)); err != nil {
		t.Fatalf("Hello from a clock that runs ahead: %v", err)
	}
	if err := c.VerifyHello(hello, sent.Add(HandshakeWindow)); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("replay at the end of its validity: %v", err)
	}
}

func TestUnauthenticatedConnectionIsClosedAfterTheDeadline(t *testing.T) {
	secret := testSecret(0x01)
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	auth := rpc.NewConnAuth()
	ln := newAuthListener(raw, auth)
	ln.timeout = 200 * time.Millisecond
	srv := rpc.NewServer(New(Config{NodeID: "b", Secret: secret}))
	srv.Auth = auth
	serveListener(t, clusterMux(t, srv), ln, auth)

	authenticated, _, err := Dialer{Self: "a", Secret: secret}.Dial(handshakeContext(t), "b", raw.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer authenticated.Close()

	idle, err := net.Dial("tcp", raw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	if err := idle.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(idle); err != nil {
		t.Fatalf("idle connection still open: %v", err)
	}

	_, err = rpc.NewDRPCClusterClient(authenticated).HasChunk(handshakeContext(t), &rpc.ChunkRef{Hash: "h"})
	if drpcerr.Code(err) != codeUnimplemented {
		t.Fatalf("authenticated connection after the deadline: %v", err)
	}
}

func TestHandshakeOverTLS(t *testing.T) {
	cert, key, ca := writeSelfSignedTLS(t)
	srvCfg, cliCfg, err := BuildTLSConfigs(TLSOptions{CertFile: cert, KeyFile: key, CAFile: ca, ServerName: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	secret := testSecret(0x01)

	t.Run("bound identity checks the certificate of the node that answers", func(t *testing.T) {
		cases := []struct {
			nodeID  NodeID
			wantErr error
		}{
			{nodeID: "localhost"},
			{nodeID: "intruder", wantErr: ErrPeerIdentity},
		}
		for _, tc := range cases {
			addr := serveCluster(t, New(Config{NodeID: tc.nodeID, Secret: secret}), srvCfg)
			dialer := Dialer{Self: "hangar-test", Secret: secret, TLS: cliCfg, BindNodeIdentity: true}

			conn, _, err := dialer.Dial(handshakeContext(t), tc.nodeID, addr)
			if conn != nil {
				_ = conn.Close()
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("dial %s: %v, want %v", tc.nodeID, err, tc.wantErr)
			}
		}
	})

	t.Run("a relay between two TLS sessions is refused", func(t *testing.T) {
		target := serveCluster(t, New(Config{NodeID: "b", Secret: secret}), srvCfg)
		relay := relayTLS(t, target, srvCfg, cliCfg)

		conn, _, err := Dialer{Self: "a", Secret: secret, TLS: cliCfg}.Dial(handshakeContext(t), "b", relay)
		if conn != nil {
			_ = conn.Close()
		}
		if !errors.Is(err, ErrAuthFailed) {
			t.Fatalf("err = %v, want %v", err, ErrAuthFailed)
		}
	})
}

// relayTLS is a host that holds a certificate the cluster trusts, but not the secret.
func relayTLS(t *testing.T, target string, srvCfg, cliCfg *tls.Config) string {
	t.Helper()

	ln, err := tls.Listen("tcp", "127.0.0.1:0", srvCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		victim, err := ln.Accept()
		if err != nil {
			return
		}
		defer victim.Close()
		upstream, err := tls.Dial("tcp", target, cliCfg)
		if err != nil {
			return
		}
		defer upstream.Close()
		go func() { _, _ = io.Copy(upstream, victim) }()
		_, _ = io.Copy(victim, upstream)
	}()
	return ln.Addr().String()
}

func TestDialedLegacyConnectionClosesWhenTheUpgradeEnds(t *testing.T) {
	c := upgradingCluster(Config{NodeID: "a", Secret: testSecret(0x01)})
	host := newLegacyHost()
	addr := serveHandler(t, clusterMux(t, &host), nil, host.auth)
	pool := NewConnPool(c.dialer(), func(NodeID) string { return addr })
	t.Cleanup(pool.Close)

	conn, err := pool.Get(handshakeContext(t), "peer")
	if err != nil {
		t.Fatalf("dial during the upgrade: %v", err)
	}
	c.OnHeartbeat(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion})

	select {
	case <-conn.Closed():
	case <-handshakeContext(t).Done():
		t.Fatal("connection to a node that never authenticated is still open")
	}
	if c.legacyPeers.add(conn) {
		t.Fatal("a dial that ends after the upgrade keeps its connection")
	}
}

// heartbeatHost poses as an older release and sends one heartbeat of its choice.
type heartbeatHost struct {
	legacyHost
	heartbeat *rpc.Heartbeat
}

func (h *heartbeatHost) HeartbeatStream(stream rpc.DRPCCluster_HeartbeatStreamStream) error {
	if err := stream.Send(h.heartbeat); err != nil {
		return err
	}
	for {
		if _, err := stream.Recv(); err != nil {
			return err
		}
	}
}

func TestDialerIgnoresAHeartbeatTheConnectionCannotVouchFor(t *testing.T) {
	cases := []struct {
		name      string
		heartbeat *rpc.Heartbeat
		want      Status
	}{
		{name: "older release", heartbeat: &rpc.Heartbeat{NodeId: "peer", ProtoVersion: 2}, want: StatusActive},
		{name: "another node", heartbeat: &rpc.Heartbeat{NodeId: "other", ProtoVersion: 2}},
		{name: "version that needs the challenge", heartbeat: &rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := upgradingCluster(Config{NodeID: "a", Secret: testSecret(0x01), HeartbeatMS: 60000})
			host := &heartbeatHost{legacyHost: newLegacyHost(), heartbeat: tc.heartbeat}
			addr := serveHandler(t, clusterMux(t, host), nil, host.auth)
			conn, _, err := c.dialer().Dial(handshakeContext(t), "peer", addr)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()

			ctx, cancel := context.WithCancel(handshakeContext(t))
			defer cancel()
			c.SetLayoutBehindCallback(func(NodeID, uint64) { cancel() })
			tc.heartbeat.LayoutVersion = 2
			c.runStream(ctx, "peer", conn)

			if got := c.NodeStatus(NodeID(tc.heartbeat.NodeId)); got != tc.want {
				t.Fatalf("status of %s = %v, want %v", tc.heartbeat.NodeId, got, tc.want)
			}
			if !c.allowsLegacyHandshake() {
				t.Fatal("an unauthenticated host ended the upgrade")
			}
		})
	}
}

func TestAcceptorIgnoresAFalseVersionOnALegacyConnection(t *testing.T) {
	secret := testSecret(0x01)
	c := upgradingCluster(Config{NodeID: "b", Secret: secret})
	conn := dialLegacy(t, serveCluster(t, c, nil), "peer", secret)

	stream, err := rpc.NewDRPCClusterClient(conn).HeartbeatStream(handshakeContext(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err == nil {
		t.Fatal("heartbeat accepted")
	}
	if !c.allowsLegacyHandshake() {
		t.Fatal("a replayed Hello ended the upgrade")
	}
}

func TestHeartbeatAheadOfTheLayoutDoesNotEndTheUpgrade(t *testing.T) {
	c := upgradingCluster(Config{NodeID: "b", Secret: testSecret(0x01)})
	c.OnHeartbeat(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion, LayoutVersion: 2})
	if c.legacyRefused.Load() {
		t.Fatal("upgrade ended before the members of the newer layout are known")
	}
}

func TestLegacyHelloCannotMoveToAnotherNodeID(t *testing.T) {
	secret := testSecret(0x01)
	c := upgradingCluster(Config{NodeID: "b", Secret: secret})
	hello, err := BuildHello("node-10", secret)
	if err != nil {
		t.Fatal(err)
	}

	hello.NodeId, hello.Nonce = "node-1", append([]byte("0"), hello.Nonce...)
	if err := c.VerifyHello(hello, time.Now()); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("Hello of node-10 accepted as node-1: %v", err)
	}
}

func testTranscript() handshakeTranscript {
	return handshakeTranscript{
		challenge: &rpc.ChallengeRequest{NodeId: "a", Nonce: testSecret(0x0a), MinProtoVersion: 2, ProtoVersion: 3},
		reply:     &rpc.ChallengeReply{NodeId: "b", Nonce: testSecret(0x0b), MinProtoVersion: 2, ProtoVersion: 3},
		binding:   []byte("session"),
	}
}

func TestHandshakeProofCoversTheWholeTranscript(t *testing.T) {
	secret := testSecret(0x01)
	proof, err := testTranscript().proof(roleDialer, secret)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		change func(*handshakeTranscript)
	}{
		{name: "dialer id", change: func(tr *handshakeTranscript) { tr.challenge.NodeId = "c" }},
		{name: "dialer nonce", change: func(tr *handshakeTranscript) { tr.challenge.Nonce = testSecret(0x0c) }},
		{name: "dialer minimum version", change: func(tr *handshakeTranscript) { tr.challenge.MinProtoVersion = 3 }},
		{name: "dialer version", change: func(tr *handshakeTranscript) { tr.challenge.ProtoVersion = 4 }},
		{name: "acceptor id", change: func(tr *handshakeTranscript) { tr.reply.NodeId = "c" }},
		{name: "acceptor nonce", change: func(tr *handshakeTranscript) { tr.reply.Nonce = testSecret(0x0c) }},
		{name: "acceptor minimum version", change: func(tr *handshakeTranscript) { tr.reply.MinProtoVersion = 3 }},
		{name: "acceptor version", change: func(tr *handshakeTranscript) { tr.reply.ProtoVersion = 4 }},
		{name: "TLS session", change: func(tr *handshakeTranscript) { tr.binding = []byte("another") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			changed := testTranscript()
			tc.change(&changed)
			if err := changed.verify(roleDialer, proof, [][]byte{secret}); !errors.Is(err, ErrAuthFailed) {
				t.Fatalf("proof accepted: %v", err)
			}
		})
	}
}

func TestHandshakeProofFormatIsStable(t *testing.T) {
	proof, err := testTranscript().proof(roleAcceptor, testSecret(0x01))
	if err != nil {
		t.Fatal(err)
	}
	const want = "bbf18d64bb457b51be1af75aa27f4c10ed905cdb99e28dc9f776b299b6f1b825"
	if got := hex.EncodeToString(proof); got != want {
		t.Fatalf("proof = %s, want %s: nodes of two releases would refuse each other", got, want)
	}
}

func TestHandshakeRefusesItsOwnNodeID(t *testing.T) {
	c := New(Config{NodeID: "b", Secret: testSecret(0x01)})
	challenge := &rpc.ChallengeRequest{NodeId: "b", Nonce: testSecret(0x0a), ProtoVersion: ProtoVersion, MinProtoVersion: MinProtoVersion}
	if _, _, err := c.AnswerChallenge(challenge, nil); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("acceptor answered its own id: %v", err)
	}
	if err := c.dialer().checkAcceptor("", "b", nil); !errors.Is(err, ErrUnexpectedPeer) {
		t.Fatalf("dialer accepted its own id: %v", err)
	}
}

func TestRuntimeEndsTheUpgradeForGood(t *testing.T) {
	loadTestServerConfig(t)
	secret := testSecret(0x01)
	start := func(t *testing.T) *Runtime {
		t.Helper()
		rt, err := Start(context.Background(), Config{NodeID: "b", Listen: freeAddrRuntime(t), Secret: secret, HeartbeatMS: 60000})
		if err != nil {
			t.Fatalf("start: %v", err)
		}
		t.Cleanup(rt.Stop)
		if err := rt.Cluster.LoadLayout(); err != nil {
			t.Fatalf("load layout: %v", err)
		}
		return rt
	}

	rt := start(t)
	members := &Layout{Version: 1, Nodes: []LayoutNode{{ID: "b", Addr: rt.Addr()}, {ID: "peer", Addr: freeAddrRuntime(t)}}}
	if err := rt.Cluster.ApplyLayout(members); err != nil {
		t.Fatalf("apply layout: %v", err)
	}
	conn := dialLegacy(t, rt.Addr(), "peer", secret)
	rt.Cluster.OnHeartbeat(&rpc.Heartbeat{NodeId: "peer", ProtoVersion: ProtoVersion, LayoutVersion: 1})
	select {
	case <-conn.Closed():
	case <-handshakeContext(t).Done():
		t.Fatal("legacy connection still open")
	}
	rt.Stop()

	restarted := start(t)
	if restarted.Cluster.ClusterProtocol() >= rpc.MutualProtoVersion {
		t.Fatal("the restarted node already knows the version of its peer")
	}
	if restarted.Cluster.allowsLegacyHandshake() {
		t.Fatal("the restarted node accepts older handshakes again")
	}
}
