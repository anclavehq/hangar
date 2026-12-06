package rpc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/anclavehq/hangar/internal/storage"
)

const chunkStreamFrameSize = 64 * 1024

const (
	maxRPCChunkBytes = 128 << 20
	maxGCLiveBytes   = 1 << 30
)

const maxStateQueryKeys = 1024

func (s *Server) PutMetadata(ctx context.Context, record *MetadataRecord) (*MetadataAck, error) {
	if s.Metadata == nil {
		return s.DRPCClusterUnimplementedServer.PutMetadata(ctx, record)
	}
	if record == nil {
		return &MetadataAck{Ok: false, Error: "nil record"}, nil
	}
	newer, err := s.Metadata.PutMetadata(record)
	if err != nil {
		return &MetadataAck{Ok: false, Error: err.Error()}, nil
	}
	return &MetadataAck{Ok: newer == 0, NewerClock: newer}, nil
}

func (s *Server) LockKey(ctx context.Context, req *KeyLease) (*KeyLeaseGrant, error) {
	if s.Metadata == nil {
		return s.DRPCClusterUnimplementedServer.LockKey(ctx, req)
	}
	return s.Metadata.LockKey(req)
}

func (s *Server) UnlockKey(ctx context.Context, req *KeyLease) (*Ack, error) {
	if s.Metadata == nil {
		return s.DRPCClusterUnimplementedServer.UnlockKey(ctx, req)
	}
	s.Metadata.UnlockKey(req)
	return &Ack{Ok: true}, nil
}

func (s *Server) GetMetadata(ctx context.Context, k *MetadataKey) (*MetadataRecord, error) {
	if s.Metadata == nil {
		return s.DRPCClusterUnimplementedServer.GetMetadata(ctx, k)
	}
	if k == nil {
		return &MetadataRecord{}, nil
	}
	return s.Metadata.GetMetadata(k.Bucket, k.Key)
}

func (s *Server) MetadataVersions(ctx context.Context, req *MetadataKeys) (*MetadataRecords, error) {
	if s.Metadata == nil {
		return s.DRPCClusterUnimplementedServer.MetadataVersions(ctx, req)
	}
	if len(req.GetKeys()) > maxStateQueryKeys {
		return nil, fmt.Errorf("metadata versions: %d keys requested, at most %d", len(req.GetKeys()), maxStateQueryKeys)
	}

	out := &MetadataRecords{Records: make([]*MetadataRecord, 0, len(req.GetKeys()))}
	for _, k := range req.GetKeys() {
		record, err := s.Metadata.MetadataVersion(k.Bucket, k.Key, req.GetRestoreCut())
		if err != nil {
			return nil, err
		}
		record.Metadata = nil
		out.Records = append(out.Records, record)
	}
	return out, nil
}

// ListMetadata streams the copies this node holds under prefix, from start on, in key order. Each
// entry carries its ballot, and deleted records come as tombstones, so the caller can merge the
// listings of several nodes. The key is the bucket and object key joined by a slash.
func (s *Server) ListMetadata(req *ListRequest, stream DRPCCluster_ListMetadataStream) error {
	if s.Metadata == nil {
		return s.DRPCClusterUnimplementedServer.ListMetadata(req, stream)
	}
	if req == nil {
		return nil
	}

	var sendErr error
	err := s.Metadata.ScanMetadata(req.Prefix, req.Start, func(entry *MetadataEntry) bool {
		if err := stream.Send(entry); err != nil {
			sendErr = err
			return false
		}
		return true
	})
	if sendErr != nil {
		return sendErr
	}
	return err
}

func (s *Server) BucketUsage(ctx context.Context, req *BucketUsageRequest) (*BucketUsageReply, error) {
	if s.Metadata == nil {
		return s.DRPCClusterUnimplementedServer.BucketUsage(ctx, req)
	}
	return s.Metadata.BucketUsage(req.GetBucket())
}

func (s *Server) HasChunk(ctx context.Context, ref *ChunkRef) (*ChunkPresence, error) {
	if s.Chunks == nil {
		return s.DRPCClusterUnimplementedServer.HasChunk(ctx, ref)
	}
	if ref == nil {
		return &ChunkPresence{Present: false}, nil
	}
	if err := storage.ValidateChunkKey(ref.Hash); err != nil {
		return nil, fmt.Errorf("has chunk: %w", err)
	}
	ok, err := s.chunkPresent(ref)
	if err != nil {
		return nil, err
	}
	return &ChunkPresence{Hash: ref.Hash, ShardIdx: ref.ShardIdx, Present: ok}, nil
}

func (s *Server) chunkPresent(ref *ChunkRef) (bool, error) {
	if ref.Touch {
		return s.Chunks.TouchChunk(ref.Hash)
	}
	return s.Chunks.HasChunk(ref.Hash)
}

func (s *Server) HasChunks(ctx context.Context, batch *ChunkRefBatch) (*ChunkPresenceBatch, error) {
	if s.Chunks == nil {
		return s.DRPCClusterUnimplementedServer.HasChunks(ctx, batch)
	}
	if batch == nil {
		return &ChunkPresenceBatch{}, nil
	}
	out := &ChunkPresenceBatch{Entries: make([]*ChunkPresence, 0, len(batch.Refs))}
	for _, r := range batch.Refs {
		if err := storage.ValidateChunkKey(r.Hash); err != nil {
			return nil, fmt.Errorf("has chunks: %w", err)
		}
		ok, err := s.chunkPresent(r)
		if err != nil {
			return nil, err
		}
		out.Entries = append(out.Entries, &ChunkPresence{Hash: r.Hash, ShardIdx: r.ShardIdx, Present: ok})
	}
	return out, nil
}

func (s *Server) PutChunk(stream DRPCCluster_PutChunkStream) error {
	if s.Chunks == nil {
		return s.DRPCClusterUnimplementedServer.PutChunk(stream)
	}

	var hash string
	var shard int32
	var buf bytes.Buffer

	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hash == "" {
			hash = msg.Hash
			shard = msg.ShardIdx
		}
		if len(msg.Payload) > 0 {
			if buf.Len()+len(msg.Payload) > maxRPCChunkBytes {
				return stream.SendAndClose(&PutChunkAck{Stored: false, Error: "chunk exceeds size limit"})
			}
			buf.Write(msg.Payload)
		}
		if msg.Last {
			break
		}
	}

	if hash == "" {
		return stream.SendAndClose(&PutChunkAck{Stored: false, Error: "empty stream"})
	}
	if err := storage.ValidateChunkKey(hash); err != nil {
		return stream.SendAndClose(&PutChunkAck{Stored: false, Error: err.Error()})
	}
	if err := s.Chunks.PutChunk(hash, buf.Bytes()); err != nil {
		return stream.SendAndClose(&PutChunkAck{Stored: false, Error: err.Error()})
	}
	_ = shard
	return stream.SendAndClose(&PutChunkAck{Stored: true})
}

func (s *Server) GetChunk(ref *ChunkRef, stream DRPCCluster_GetChunkStream) error {
	if s.Chunks == nil {
		return s.DRPCClusterUnimplementedServer.GetChunk(ref, stream)
	}
	if ref == nil {
		return errors.New("nil ref")
	}
	if err := storage.ValidateChunkKey(ref.Hash); err != nil {
		return fmt.Errorf("get chunk: %w", err)
	}
	rc, err := s.Chunks.OpenChunk(ref.Hash)
	if err != nil {
		return err
	}
	defer rc.Close()

	buf := make([]byte, chunkStreamFrameSize)
	for {
		n, rerr := rc.Read(buf)
		if n > 0 {
			payload := make([]byte, n)
			copy(payload, buf[:n])
			if err := stream.Send(&ChunkData{
				Hash:     ref.Hash,
				ShardIdx: ref.ShardIdx,
				Payload:  payload,
				Last:     rerr == io.EOF,
			}); err != nil {
				return err
			}
		}
		if rerr == io.EOF {
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

func (s *Server) DeleteChunkReplica(ctx context.Context, ref *ChunkRef) (*Ack, error) {
	if s.Chunks == nil {
		return s.DRPCClusterUnimplementedServer.DeleteChunkReplica(ctx, ref)
	}
	if ref == nil {
		return &Ack{Ok: false, Error: "nil ref"}, nil
	}
	if err := storage.ValidateChunkKey(ref.Hash); err != nil {
		return &Ack{Ok: false, Error: err.Error()}, nil
	}
	if err := s.Chunks.DeleteChunkReplica(ref.Hash); err != nil {
		return &Ack{Ok: false, Error: err.Error()}, nil
	}
	return &Ack{Ok: true}, nil
}

func (s *Server) IncRefs(ctx context.Context, d *RefDelta) (*Ack, error) {
	return &Ack{Ok: true}, nil
}

func (s *Server) DecRefs(ctx context.Context, d *RefDelta) (*Ack, error) {
	return &Ack{Ok: true}, nil
}

func (s *Server) PullReplicationLog(ctx context.Context, req *ReplicationLogRequest) (*ReplicationLogBatch, error) {
	if s.Replication == nil {
		return s.DRPCClusterUnimplementedServer.PullReplicationLog(ctx, req)
	}
	if req == nil {
		return nil, errors.New("nil replication log request")
	}
	if err := s.Auth.checkPeer(ctx, req.NodeId); err != nil {
		return nil, err
	}
	return s.Replication.PullLog(req)
}

func (s *Server) NotifyReplication(ctx context.Context, notice *ReplicationNotice) (*Ack, error) {
	if s.Replication == nil {
		return s.DRPCClusterUnimplementedServer.NotifyReplication(ctx, notice)
	}
	s.Replication.Notify(notice)
	return &Ack{Ok: true}, nil
}

func (s *Server) ReplicationSnapshot(req *ReplicationSnapshotRequest, stream DRPCCluster_ReplicationSnapshotStream) error {
	if s.Replication == nil {
		return s.DRPCClusterUnimplementedServer.ReplicationSnapshot(req, stream)
	}
	return s.Replication.Snapshot(req.GetRestoreCut(), stream.Send)
}

func (s *Server) ReplicationStates(ctx context.Context, req *ReplicatedKeys) (*HeldRecords, error) {
	if s.Replication == nil {
		return s.DRPCClusterUnimplementedServer.ReplicationStates(ctx, req)
	}
	if len(req.GetKeys()) > maxStateQueryKeys {
		return nil, fmt.Errorf("replication states: %d keys requested, at most %d", len(req.GetKeys()), maxStateQueryKeys)
	}
	records, err := s.Replication.States(req.GetKeys())
	if err != nil {
		return nil, err
	}
	return &HeldRecords{Records: records}, nil
}

func (s *Server) SeenMarks(ctx context.Context, req *SeenMarksRequest) (*ObservedMarks, error) {
	if s.Replication == nil {
		return s.DRPCClusterUnimplementedServer.SeenMarks(ctx, req)
	}
	if err := s.Auth.checkPeer(ctx, req.GetNodeId()); err != nil {
		return nil, err
	}
	return s.Replication.ObservedMarks(req.GetNodeId())
}

func (s *Server) Join(ctx context.Context, req *JoinRequest) (*JoinResponse, error) {
	if s.Joiner == nil {
		return s.DRPCClusterUnimplementedServer.Join(ctx, req)
	}
	if req == nil {
		return &JoinResponse{Accepted: false, Error: "nil request"}, nil
	}
	if err := s.Auth.checkPeer(ctx, req.Id); err != nil {
		return nil, err
	}
	return s.Joiner.Join(req)
}

func (s *Server) ReplicaCatchup(cursor *CatchupCursor, stream DRPCCluster_ReplicaCatchupStream) error {
	if s.Catchup == nil {
		return s.DRPCClusterUnimplementedServer.ReplicaCatchup(cursor, stream)
	}
	if cursor == nil {
		return nil
	}
	var sendErr error
	err := s.Catchup.ReplicaCatchup(cursor.LastSeq, func(w *WALEntry) bool {
		if err := stream.Send(w); err != nil {
			sendErr = err
			return false
		}
		return true
	})
	if sendErr != nil {
		return sendErr
	}
	return err
}

func (s *Server) GetLayout(ctx context.Context, req *LayoutRequest) (*LayoutResponse, error) {
	if s.Layout == nil {
		return s.DRPCClusterUnimplementedServer.GetLayout(ctx, req)
	}
	if req == nil {
		return &LayoutResponse{}, nil
	}
	raw, err := s.Layout.GetLayout(req.Version)
	if err != nil {
		return nil, err
	}
	return &LayoutResponse{SignedLayout: raw}, nil
}

func (s *Server) GCBegin(ctx context.Context, session *GCSession) (*GCHeld, error) {
	if s.GC == nil {
		return s.DRPCClusterUnimplementedServer.GCBegin(ctx, session)
	}
	return s.GC.Begin(session)
}

func (s *Server) GCHeldChunks(session *GCSession, stream DRPCCluster_GCHeldChunksStream) error {
	if s.GC == nil {
		return s.DRPCClusterUnimplementedServer.GCHeldChunks(session, stream)
	}
	return s.GC.Held(session, stream.Send)
}

func (s *Server) GCSweep(stream DRPCCluster_GCSweepStream) error {
	if s.GC == nil {
		return s.DRPCClusterUnimplementedServer.GCSweep(stream)
	}

	var id string
	var live []byte
	var held []string
	dryRun := false
	for {
		part, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if id == "" {
			id, dryRun = part.Id, part.DryRun
		}
		if len(live)+len(part.Live) > maxGCLiveBytes {
			return fmt.Errorf("gc sweep %s: live set exceeds %d bytes", id, maxGCLiveBytes)
		}
		live = append(live, part.Live...)
		held = append(held, part.Held...)
	}

	reply, err := s.GC.Sweep(id, live, held, dryRun)
	if err != nil {
		return err
	}
	return stream.SendAndClose(reply)
}

func (s *Server) GCEnd(ctx context.Context, session *GCSession) (*Ack, error) {
	if s.GC == nil {
		return s.DRPCClusterUnimplementedServer.GCEnd(ctx, session)
	}
	s.GC.End(session)
	return &Ack{Ok: true}, nil
}

func (s *Server) ClusterBackup(ctx context.Context, step *BackupStep) (*BackupReport, error) {
	if s.Backup == nil {
		return s.DRPCClusterUnimplementedServer.ClusterBackup(ctx, step)
	}
	return s.Backup.Step(step)
}
