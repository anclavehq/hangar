package cluster

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"storj.io/drpc/drpcconn"
	"storj.io/drpc/drpcmanager"
	"storj.io/drpc/drpcwire"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

var (
	ErrAuthFailed      = errors.New("hmac handshake failed")
	ErrVersionMismatch = errors.New("protocol version mismatch")
	ErrPeerUnavailable = errors.New("peer unavailable")
)

const (
	HandshakeWindow = 30 * time.Second
	helloNonceBytes = 16
)

// maxPeerAnswerBytes is far above maxRecordBytes: releases before that limit logged larger records,
// and a node that cannot read one never pulls the changes behind it.
const maxPeerAnswerBytes = 64 << 20

const (
	ProtoVersion    = rpc.ProtoVersion
	MinProtoVersion = rpc.MinProtoVersion
)

// negotiateProtocol returns the protocol a connection to a peer speaking minVersion to maxVersion
// uses: the highest version both sides speak. A peer that sends no range speaks only maxVersion,
// and one that sends no version speaks version 1.
func negotiateProtocol(minVersion, maxVersion uint32) (uint32, error) {
	if maxVersion == 0 {
		maxVersion = 1
	}
	if minVersion == 0 || minVersion > maxVersion {
		minVersion = maxVersion
	}
	version := min(ProtoVersion, maxVersion)
	if version < max(MinProtoVersion, minVersion) {
		return 0, fmt.Errorf("%w: the peer speaks versions %d to %d, this node %d to %d", ErrVersionMismatch, minVersion, maxVersion, MinProtoVersion, ProtoVersion)
	}
	return version, nil
}

type replayGuard struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newReplayGuard() *replayGuard {
	return &replayGuard{seen: make(map[string]time.Time)}
}

func (g *replayGuard) observe(nonce []byte, now time.Time, window time.Duration) bool {
	if g == nil || len(nonce) == 0 {
		return true
	}

	key := string(nonce)

	g.mu.Lock()
	defer g.mu.Unlock()

	for k, t := range g.seen {
		if now.Sub(t) > window {
			delete(g.seen, k)
		}
	}

	if _, ok := g.seen[key]; ok {
		return false
	}

	g.seen[key] = now
	return true
}

func SecretFingerprint(secret []byte) string {
	if len(secret) == 0 {
		return ""
	}
	sum := sha256.Sum256(secret)
	return fmt.Sprintf("%x", sum[:8])
}

func BuildHello(nodeID string, secret []byte) (*rpc.Hello, error) {
	nonce := make([]byte, helloNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}

	ts := time.Now().UnixMilli()

	return &rpc.Hello{
		NodeId:          nodeID,
		Nonce:           nonce,
		Ts:              ts,
		Hmac:            helloMAC(secret, nodeID, nonce, ts),
		ProtoVersion:    ProtoVersion,
		MinProtoVersion: MinProtoVersion,
	}, nil
}

func helloMAC(secret []byte, nodeID string, nonce []byte, ts int64) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(nodeID))
	mac.Write(nonce)

	var tsBuf [8]byte
	binary.BigEndian.PutUint64(tsBuf[:], uint64(ts))
	mac.Write(tsBuf[:])

	return mac.Sum(nil)
}

func VerifyHello(h *rpc.Hello, secret []byte, knownPeers map[string]struct{}, now time.Time) error {
	// The MAC covers the node id and the nonce without their lengths: another split of the same
	// bytes would pass as another node with an unseen nonce.
	if h == nil || h.NodeId == "" || len(h.Nonce) != helloNonceBytes || len(h.Hmac) == 0 {
		return ErrAuthFailed
	}

	if knownPeers != nil {
		if _, ok := knownPeers[h.NodeId]; !ok {
			return ErrAuthFailed
		}
	}

	skew := now.UnixMilli() - h.Ts
	if skew < 0 {
		skew = -skew
	}
	if time.Duration(skew)*time.Millisecond > HandshakeWindow {
		return ErrAuthFailed
	}

	expected := helloMAC(secret, h.NodeId, h.Nonce, h.Ts)
	if !hmac.Equal(expected, h.Hmac) {
		return ErrAuthFailed
	}

	_, err := negotiateProtocol(h.MinProtoVersion, h.ProtoVersion)
	return err
}

func newPeerConn(tr net.Conn) *drpcconn.Conn {
	// The pool shares this connection between calls: a hard cancel of one call, such as a timeout
	// or a listing stopped early, would close it under the others, which then fail with
	// "context canceled". A soft cancel sends a cancel frame and keeps the transport.
	return drpcconn.NewWithOptions(tr, drpcconn.Options{Manager: drpcmanager.Options{
		SoftCancel: true,
		Reader:     drpcwire.ReaderOptions{MaximumBufferSize: maxPeerAnswerBytes},
	}})
}
