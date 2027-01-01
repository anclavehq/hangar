package rpc

import (
	"context"
	"errors"
	"io"
	"time"

	"storj.io/drpc"
	"storj.io/drpc/drpccache"
	"storj.io/drpc/drpcctx"
)

var (
	errNoConnection  = errors.New("cluster: the handshake needs a connection of its own")
	errNoChallenge   = errors.New("cluster: no challenge is pending on this connection")
	errLegacyRefused = errors.New("cluster: every node speaks a newer protocol: upgrade this node")
)

const (
	ProtoVersion uint32 = 3

	// MinProtoVersion is the oldest protocol this release still speaks. Each release keeps its
	// predecessor's version here, so a cluster upgrades one node at a time.
	MinProtoVersion uint32 = 2

	// MutualProtoVersion brought the handshake in which each side answers a fresh challenge. The
	// Hello of older releases proves nothing about the node that answers and is valid on any node.
	MutualProtoVersion uint32 = 3
)

type Bridge interface {
	VerifyHello(h *Hello, now time.Time) error
	AnswerChallenge(request *ChallengeRequest, tr drpc.Transport) (*ChallengeReply, ProofCheck, error)
	BuildHeartbeat() *Heartbeat
	OnHeartbeat(h *Heartbeat)
	ViewVersion() uint64
	LayoutVersion() uint64
}

type ProofCheck func(proof []byte) error

// IdentityVerifier checks that the transport a handshake arrived on belongs to the node it names,
// beyond the shared secret.
type IdentityVerifier interface {
	VerifyPeerIdentity(nodeID string, tr drpc.Transport) error
}

type MetadataHandler interface {
	PutMetadata(record *MetadataRecord) (newerClock uint64, err error)
	GetMetadata(bucket, key string) (*MetadataRecord, error)
	MetadataVersion(bucket, key, restoreCut string) (*MetadataRecord, error)
	ScanMetadata(prefix, start string, fn func(entry *MetadataEntry) bool) error
	BucketUsage(bucket string) (*BucketUsageReply, error)
	LockKey(request *KeyLease) (*KeyLeaseGrant, error)
	UnlockKey(request *KeyLease)
}

type ChunkHandler interface {
	PutChunk(hash string, payload []byte) error
	OpenChunk(hash string) (io.ReadCloser, error)
	HasChunk(hash string) (bool, error)
	TouchChunk(hash string) (bool, error)
	DeleteChunkReplica(hash string) error
}

// GCHandler runs this node's part of a cluster garbage collection: a window in which it records
// the chunks writers reuse, then a sweep of its chunks against the live set the leader marked.
type GCHandler interface {
	Begin(session *GCSession) (*GCHeld, error)
	Held(session *GCSession, send func(*GCHeld) error) error
	Sweep(id string, live []byte, held []string, dryRun bool) (*GCSweepReply, error)
	End(session *GCSession)
}

// BackupHandler runs this node's part of a cluster backup.
type BackupHandler interface {
	Step(step *BackupStep) (*BackupReport, error)
}

type LayoutHandler interface {
	GetLayout(version uint64) ([]byte, error)
}

type ReplicationHandler interface {
	PullLog(req *ReplicationLogRequest) (*ReplicationLogBatch, error)
	Notify(notice *ReplicationNotice)
	Snapshot(restoreCut string, send func(*ReplicationSnapshotChunk) error) error
	States(keys [][]byte) ([]*HeldRecord, error)
	ObservedMarks(node string) (*ObservedMarks, error)
}

type CatchupHandler interface {
	ReplicaCatchup(afterSeq uint64, fn func(*WALEntry) bool) error
}

type JoinHandler interface {
	Join(req *JoinRequest) (*JoinResponse, error)
}

type Server struct {
	DRPCClusterUnimplementedServer

	bridge      Bridge
	Metadata    MetadataHandler
	Chunks      ChunkHandler
	Layout      LayoutHandler
	Replication ReplicationHandler
	Catchup     CatchupHandler
	GC          GCHandler
	Backup      BackupHandler
	Joiner      JoinHandler
	Auth        *ConnAuth
}

func NewServer(b Bridge) *Server {
	return &Server{bridge: b}
}

func (s *Server) Handshake(ctx context.Context, h *Hello) (*HelloAck, error) {
	if s.bridge == nil {
		return s.DRPCClusterUnimplementedServer.Handshake(ctx, h)
	}

	if err := s.bridge.VerifyHello(h, time.Now()); err != nil {
		return &HelloAck{Accepted: false, Reason: err.Error(), ProtoVersion: ProtoVersion, MinProtoVersion: MinProtoVersion}, nil
	}

	tr, hasTransport := drpcctx.Transport(ctx)
	if hasTransport {
		if err := s.verifyIdentity(h.NodeId, tr); err != nil {
			return &HelloAck{Accepted: false, Reason: err.Error(), ProtoVersion: ProtoVersion, MinProtoVersion: MinProtoVersion}, nil
		}
		if !s.Auth.MarkLegacy(tr, h.NodeId) {
			return &HelloAck{Accepted: false, Reason: errLegacyRefused.Error(), ProtoVersion: ProtoVersion, MinProtoVersion: MinProtoVersion}, nil
		}
	}

	return s.acceptedAck(), nil
}

func (s *Server) acceptedAck() *HelloAck {
	return &HelloAck{
		Accepted:        true,
		ViewVersion:     s.bridge.ViewVersion(),
		LayoutVersion:   s.bridge.LayoutVersion(),
		ProtoVersion:    ProtoVersion,
		MinProtoVersion: MinProtoVersion,
	}
}

func (s *Server) verifyIdentity(nodeID string, tr drpc.Transport) error {
	verifier, ok := s.bridge.(IdentityVerifier)
	if !ok {
		return nil
	}
	return verifier.VerifyPeerIdentity(nodeID, tr)
}

type pendingChallengeKey struct{}

type pendingChallenge struct {
	nodeID string
	check  ProofCheck
}

func (s *Server) Challenge(ctx context.Context, request *ChallengeRequest) (*ChallengeReply, error) {
	if s.bridge == nil {
		return s.DRPCClusterUnimplementedServer.Challenge(ctx, request)
	}

	connection := drpccache.FromContext(ctx)
	tr, ok := drpcctx.Transport(ctx)
	if !ok || connection == nil {
		return nil, errNoConnection
	}

	reply, check, err := s.bridge.AnswerChallenge(request, tr)
	if err != nil {
		return nil, err
	}

	connection.Store(pendingChallengeKey{}, &pendingChallenge{nodeID: request.NodeId, check: check})
	return reply, nil
}

func (s *Server) Authenticate(ctx context.Context, request *AuthenticateRequest) (*HelloAck, error) {
	if s.bridge == nil {
		return s.DRPCClusterUnimplementedServer.Authenticate(ctx, request)
	}

	connection := drpccache.FromContext(ctx)
	tr, ok := drpcctx.Transport(ctx)
	if !ok || connection == nil {
		return nil, errNoConnection
	}

	pending, _ := connection.Load(pendingChallengeKey{}).(*pendingChallenge)
	connection.Store(pendingChallengeKey{}, nil)
	if pending == nil {
		return nil, errNoChallenge
	}
	if err := pending.check(request.Proof); err != nil {
		return nil, err
	}
	if err := s.verifyIdentity(pending.nodeID, tr); err != nil {
		return nil, err
	}

	s.Auth.Mark(tr, pending.nodeID)
	return s.acceptedAck(), nil
}

func (s *Server) HeartbeatStream(stream DRPCCluster_HeartbeatStreamStream) error {
	if s.bridge == nil {
		return s.DRPCClusterUnimplementedServer.HeartbeatStream(stream)
	}

	for {
		hb, err := stream.Recv()
		if err != nil {
			return err
		}
		if err := s.Auth.checkHeartbeat(stream.Context(), hb); err != nil {
			return err
		}

		s.bridge.OnHeartbeat(hb)

		if err := stream.Send(s.bridge.BuildHeartbeat()); err != nil {
			return err
		}
	}
}

var _ DRPCClusterServer = (*Server)(nil)
