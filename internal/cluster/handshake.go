package cluster

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/phuslu/log"
	"storj.io/drpc"
	"storj.io/drpc/drpcconn"
	"storj.io/drpc/drpcerr"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	handshakeNonceBytes = 32
	channelBindingBytes = 32
	channelBindingLabel = "EXPORTER-hangar-cluster-handshake"

	// handshakeKeyInfo derives a key used for nothing else, so that a proof, which covers bytes the
	// peer chose, can never pass as the MAC of an older Hello or as a layout signature.
	handshakeKeyInfo = "hangar cluster handshake"

	legacyRefusedKey = "clusterhandshake:legacy-refused"
)

const (
	codeUnimplemented   = drpcerr.Unimplemented
	codeUnauthenticated = 16
)

type handshakeRole string

const (
	roleDialer   handshakeRole = "dialer"
	roleAcceptor handshakeRole = "acceptor"
)

var (
	ErrLegacyHandshake = errors.New("cluster: every node speaks protocol version 3 or later, and this one connects with an older handshake: upgrade it")
	ErrUnexpectedPeer  = errors.New("cluster: another node answers at this address")
)

type handshakeTranscript struct {
	challenge *rpc.ChallengeRequest
	reply     *rpc.ChallengeReply
	binding   []byte
}

func (t handshakeTranscript) proof(role handshakeRole, secret []byte) ([]byte, error) {
	key, err := crypto.DeriveKey(secret, nil, []byte(handshakeKeyInfo))
	if err != nil {
		return nil, fmt.Errorf("derive the handshake key: %w", err)
	}

	mac := hmac.New(sha256.New, key)
	fields := [][]byte{
		[]byte(role),
		[]byte(t.challenge.NodeId),
		t.challenge.Nonce,
		[]byte(t.reply.NodeId),
		t.reply.Nonce,
		t.binding,
	}
	for _, field := range fields {
		mac.Write(binary.BigEndian.AppendUint32(nil, uint32(len(field))))
		mac.Write(field)
	}
	versions := []uint32{t.challenge.MinProtoVersion, t.challenge.ProtoVersion, t.reply.MinProtoVersion, t.reply.ProtoVersion}
	for _, version := range versions {
		mac.Write(binary.BigEndian.AppendUint32(nil, version))
	}
	return mac.Sum(nil), nil
}

func (t handshakeTranscript) verify(role handshakeRole, proof []byte, secrets [][]byte) error {
	for _, secret := range secrets {
		expected, err := t.proof(role, secret)
		if err != nil {
			return err
		}
		if hmac.Equal(expected, proof) {
			return nil
		}
	}
	return ErrAuthFailed
}

func newHandshakeNonce() ([]byte, error) {
	nonce := make([]byte, handshakeNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("handshake nonce: %w", err)
	}
	return nonce, nil
}

// channelBinding ties a handshake to the TLS session it runs in, so that a host holding a valid
// certificate but not the secret cannot relay it between two nodes.
func channelBinding(tr drpc.Transport) ([]byte, error) {
	if conn, ok := tr.(*authConn); ok {
		tr = conn.Conn
	}
	conn, ok := tr.(*tls.Conn)
	if !ok {
		return nil, nil
	}

	state := conn.ConnectionState()
	binding, err := state.ExportKeyingMaterial(channelBindingLabel, nil, channelBindingBytes)
	if err != nil {
		return nil, fmt.Errorf("bind the handshake to the TLS session: %w", err)
	}
	return binding, nil
}

type Dialer struct {
	Self             NodeID
	Secret           []byte
	PreviousSecret   []byte
	TLS              *tls.Config
	BindNodeIdentity bool

	legacy *legacyPeers
}

// legacyPeers holds the connections this node opened with the handshake of older releases, which
// does not authenticate the node that answers.
type legacyPeers struct {
	allowed func() bool

	mu      sync.Mutex
	refused bool
	conns   map[*drpcconn.Conn]struct{}
}

func newLegacyPeers(allowed func() bool) *legacyPeers {
	return &legacyPeers{allowed: allowed, conns: map[*drpcconn.Conn]struct{}{}}
}

func (l *legacyPeers) add(conn *drpcconn.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.refused {
		return false
	}
	for known := range l.conns {
		select {
		case <-known.Closed():
			delete(l.conns, known)
		default:
		}
	}
	l.conns[conn] = struct{}{}
	return true
}

func (l *legacyPeers) has(conn *drpcconn.Conn) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.conns[conn]
	return ok
}

func (l *legacyPeers) refuse() {
	l.mu.Lock()
	l.refused = true
	conns := l.conns
	l.conns = nil
	l.mu.Unlock()

	for conn := range conns {
		_ = conn.Close()
	}
}

func (c *Cluster) dialer() Dialer {
	return Dialer{
		Self:             c.cfg.NodeID,
		Secret:           c.cfg.Secret,
		PreviousSecret:   c.cfg.PreviousSecret,
		TLS:              c.cfg.TLSClient,
		BindNodeIdentity: c.cfg.BindNodeIdentity,
		legacy:           c.legacyPeers,
	}
}

// Dial connects to peer at addr. An empty peer accepts any node that holds the secret, for a seed
// known only by its address.
func (d Dialer) Dial(ctx context.Context, peer NodeID, addr string) (*drpcconn.Conn, *rpc.HelloAck, error) {
	var dialer net.Dialer
	nc, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, err
	}
	if d.TLS == nil {
		return d.Handshake(ctx, peer, nc)
	}

	cfg := d.TLS.Clone()
	if cfg.ServerName == "" {
		if host, _, _ := net.SplitHostPort(addr); host != "" {
			cfg.ServerName = host
		}
	}
	tc := tls.Client(nc, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = tc.Close()
		return nil, nil, fmt.Errorf("tls handshake: %w", err)
	}
	return d.Handshake(ctx, peer, tc)
}

func (d Dialer) Handshake(ctx context.Context, peer NodeID, tr net.Conn) (*drpcconn.Conn, *rpc.HelloAck, error) {
	conn := newPeerConn(tr)

	ack, err := d.authenticate(ctx, peer, tr, conn)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, ack, nil
}

func (d Dialer) authenticate(ctx context.Context, peer NodeID, tr net.Conn, conn *drpcconn.Conn) (*rpc.HelloAck, error) {
	nonce, err := newHandshakeNonce()
	if err != nil {
		return nil, err
	}
	challenge := &rpc.ChallengeRequest{
		NodeId:          string(d.Self),
		Nonce:           nonce,
		ProtoVersion:    ProtoVersion,
		MinProtoVersion: MinProtoVersion,
	}

	client := rpc.NewDRPCClusterClient(conn)
	reply, err := client.Challenge(ctx, challenge)
	if isUnknownRPC(err) && d.legacy != nil && d.legacy.allowed() {
		return d.authenticateLegacy(ctx, peer, tr, conn)
	}
	if err != nil {
		return nil, fmt.Errorf("handshake challenge: %w", err)
	}

	if _, err := negotiateProtocol(reply.MinProtoVersion, reply.ProtoVersion); err != nil {
		return nil, err
	}
	if len(reply.Nonce) != handshakeNonceBytes {
		return nil, ErrAuthFailed
	}
	binding, err := channelBinding(tr)
	if err != nil {
		return nil, err
	}
	transcript := handshakeTranscript{challenge: challenge, reply: reply, binding: binding}
	if err := transcript.verify(roleAcceptor, reply.Proof, acceptedSecrets(d.Secret, d.PreviousSecret)); err != nil {
		return nil, err
	}
	if err := d.checkAcceptor(peer, NodeID(reply.NodeId), tr); err != nil {
		return nil, err
	}

	proof, err := transcript.proof(roleDialer, d.Secret)
	if err != nil {
		return nil, err
	}
	ack, err := client.Authenticate(ctx, &rpc.AuthenticateRequest{Proof: proof})
	if err != nil {
		return nil, fmt.Errorf("handshake proof: %w", err)
	}
	return ack, checkAck(ack)
}

func (d Dialer) authenticateLegacy(ctx context.Context, peer NodeID, tr net.Conn, conn *drpcconn.Conn) (*rpc.HelloAck, error) {
	if peer != "" {
		if err := d.checkAcceptor(peer, peer, tr); err != nil {
			return nil, err
		}
	}

	hello, err := BuildHello(string(d.Self), d.Secret)
	if err != nil {
		return nil, err
	}
	ack, err := rpc.NewDRPCClusterClient(conn).Handshake(ctx, hello)
	if err != nil {
		return nil, err
	}
	if err := checkAck(ack); err != nil {
		return nil, err
	}
	if !d.legacy.add(conn) {
		return nil, ErrLegacyHandshake
	}
	return ack, nil
}

func (d Dialer) checkAcceptor(expected, answered NodeID, tr net.Conn) error {
	if answered == d.Self || (expected != "" && answered != expected) {
		return fmt.Errorf("%w: %q", ErrUnexpectedPeer, answered)
	}
	if !d.BindNodeIdentity {
		return nil
	}

	conn, ok := tr.(*tls.Conn)
	if !ok {
		return ErrPeerIdentity
	}
	return checkCertificate(conn.ConnectionState().PeerCertificates, string(answered))
}

func checkAck(ack *rpc.HelloAck) error {
	if ack == nil {
		return ErrAuthFailed
	}
	if !ack.Accepted {
		if ack.Reason == "" {
			return ErrAuthFailed
		}
		return errors.New("handshake rejected: " + ack.Reason)
	}
	_, err := negotiateProtocol(ack.MinProtoVersion, ack.ProtoVersion)
	return err
}

// isUnknownRPC reports whether a peer does not know the challenge. Releases before it refuse every
// call but their own handshake on a new connection as unauthenticated.
func isUnknownRPC(err error) bool {
	if err == nil {
		return false
	}
	code := drpcerr.Code(err)
	return code == codeUnimplemented || code == codeUnauthenticated
}

func acceptedSecrets(current, previous []byte) [][]byte {
	if len(previous) == 0 {
		return [][]byte{current}
	}
	return [][]byte{current, previous}
}

// AnswerChallenge proves to a dialing node that this one holds the secret, and returns the check
// of the proof that node must send back.
func (c *Cluster) AnswerChallenge(challenge *rpc.ChallengeRequest, tr drpc.Transport) (*rpc.ChallengeReply, rpc.ProofCheck, error) {
	if challenge.NodeId == "" || NodeID(challenge.NodeId) == c.cfg.NodeID || len(challenge.Nonce) != handshakeNonceBytes {
		return nil, nil, ErrAuthFailed
	}
	if _, err := negotiateProtocol(challenge.MinProtoVersion, challenge.ProtoVersion); err != nil {
		return nil, nil, err
	}

	nonce, err := newHandshakeNonce()
	if err != nil {
		return nil, nil, err
	}
	binding, err := channelBinding(tr)
	if err != nil {
		return nil, nil, err
	}
	reply := &rpc.ChallengeReply{
		NodeId:          string(c.cfg.NodeID),
		Nonce:           nonce,
		ProtoVersion:    ProtoVersion,
		MinProtoVersion: MinProtoVersion,
	}
	transcript := handshakeTranscript{challenge: challenge, reply: reply, binding: binding}
	reply.Proof, err = transcript.proof(roleAcceptor, c.cfg.Secret)
	if err != nil {
		return nil, nil, err
	}

	check := func(proof []byte) error {
		return transcript.verify(roleDialer, proof, acceptedSecrets(c.cfg.Secret, c.cfg.PreviousSecret))
	}
	return reply, check, nil
}

func (c *Cluster) allowsLegacyHandshake() bool {
	return !c.legacyRefused.Load() && c.ClusterProtocol() < rpc.MutualProtoVersion
}

func (c *Cluster) SetLegacyRefusedCallback(fn func()) {
	c.mu.Lock()
	c.legacyRefusedCB = fn
	c.mu.Unlock()
}

func (c *Cluster) settleHandshake() {
	if err := c.refuseLegacyHandshakes(); err != nil {
		log.Error().Err(err).Msg("This node will accept older cluster handshakes again after a restart.")
	}
}

// refuseLegacyHandshakes settles on the challenge once every member speaks it. The choice is
// stored: after a restart this node does not know yet what the others run, and a host posing as
// an older release must not profit from it.
func (c *Cluster) refuseLegacyHandshakes() error {
	if c.Layout() == nil || c.ClusterProtocol() < rpc.MutualProtoVersion || !c.legacyRefused.CompareAndSwap(false, true) {
		return nil
	}

	c.legacyPeers.refuse()

	c.mu.RLock()
	onRefused := c.legacyRefusedCB
	c.mu.RUnlock()
	if onRefused != nil {
		onRefused()
	}
	log.Info().Msg("Every node speaks cluster protocol version 3: connections from older releases are refused from now on.")

	db := database.LocalStore()
	if db == nil {
		return nil
	}
	if err := db.PutSilent([]byte(legacyRefusedKey), []byte{1}); err != nil {
		return fmt.Errorf("record %s: %w", legacyRefusedKey, err)
	}
	return nil
}

func (c *Cluster) loadLegacyRefused(db *database.PebbleDB) error {
	refused, err := db.Exist([]byte(legacyRefusedKey))
	if err != nil {
		return fmt.Errorf("read %s: %w", legacyRefusedKey, err)
	}
	c.legacyRefused.Store(refused)
	return nil
}
