package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/storage/ec"
)

const (
	chunkRF         = 2
	chunkRPCTimeout = 30 * time.Second
)

type ClusteredChunkStore struct {
	cl   *Cluster
	pool *ConnPool
	ec   *ec.Encoder

	local storage.LocalChunkStore
}

func NewClusteredChunkStore(cl *Cluster, pool *ConnPool) *ClusteredChunkStore {
	cs := &ClusteredChunkStore{cl: cl, pool: pool}
	if cl.ECEnabled() {
		if enc, err := ec.NewEncoder(cl.ECData(), cl.ECParity()); err == nil {
			cs.ec = enc
		}
	}
	return cs
}

func (s *ClusteredChunkStore) replicationFactor() int {
	if s.ec != nil {
		return s.ec.Total()
	}
	return chunkRF
}

func (s *ClusteredChunkStore) owners(hash string) []NodeID {
	if s.ec != nil {
		return s.ownersOrSelf(s.cl.ChunkOwnersStable(hash, s.replicationFactor()))
	}
	return s.replicatedOwners(hash)
}

func (s *ClusteredChunkStore) replicatedOwners(hash string) []NodeID {
	return s.ownersOrSelf(s.cl.ChunkOwners(hash, chunkRF))
}

func (s *ClusteredChunkStore) ownersOrSelf(owners []NodeID) []NodeID {
	if len(owners) == 0 {
		return []NodeID{s.cl.Self()}
	}
	return owners
}

func (s *ClusteredChunkStore) PutRaw(hash string, payload []byte) error {
	if s.ec != nil {
		return s.putErasureCoded(hash, payload)
	}

	owners := s.owners(hash)

	stored := 0
	var lastErr error
	for _, id := range owners {
		if id == s.cl.Self() {
			if err := s.local.PutRaw(hash, payload); err != nil {
				lastErr = err
				continue
			}
			stored++
			continue
		}
		if err := s.putRemote(id, hash, payload); err != nil {
			lastErr = err
			continue
		}
		stored++
	}

	if stored == 0 {
		if lastErr == nil {
			lastErr = errors.New("no owners stored chunk")
		}
		return lastErr
	}
	return nil
}

func (s *ClusteredChunkStore) putErasureCoded(hash string, payload []byte) error {
	owners := s.owners(hash)
	if len(owners) < s.ec.Total() {
		return fmt.Errorf("cluster: ec needs %d owners, have %d", s.ec.Total(), len(owners))
	}
	shards, err := s.ec.Encode(payload)
	if err != nil {
		return err
	}

	stored := 0
	var lastErr error
	for i, sh := range shards {
		key := ec.ShardKey(hash, i)
		owner := owners[i]
		if owner == s.cl.Self() {
			if err := s.local.PutRaw(key, sh); err != nil {
				lastErr = err
				continue
			}
			stored++
			continue
		}
		if err := s.putRemote(owner, key, sh); err != nil {
			lastErr = err
			continue
		}
		stored++
	}

	if stored < s.ec.Data() {
		if lastErr == nil {
			lastErr = fmt.Errorf("cluster: ec stored only %d/%d shards", stored, s.ec.Total())
		}
		return lastErr
	}
	return nil
}

func (s *ClusteredChunkStore) putRemote(id NodeID, hash string, payload []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), chunkRPCTimeout)
	defer cancel()

	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return err
	}

	stream, err := cli.PutChunk(ctx)
	if err != nil {
		return err
	}

	const frame = 256 * 1024
	for off := 0; off < len(payload); off += frame {
		end := off + frame
		if end > len(payload) {
			end = len(payload)
		}
		last := end == len(payload)
		if err := stream.Send(&rpc.ChunkData{Hash: hash, Payload: payload[off:end], Last: last}); err != nil {
			return err
		}
	}
	if len(payload) == 0 {
		if err := stream.Send(&rpc.ChunkData{Hash: hash, Last: true}); err != nil {
			return err
		}
	}
	ack, err := stream.CloseAndRecv()
	if err != nil {
		return err
	}
	if !ack.Stored {
		return errors.New("remote chunk not stored: " + ack.Error)
	}
	return nil
}

func (s *ClusteredChunkStore) OpenRaw(hash string) (io.ReadCloser, error) {
	if s.ec == nil {
		return s.openReplicated(hash)
	}

	rc, err := s.openErasureCoded(hash)
	if errors.Is(err, storage.ErrChunkNotFound) {
		return s.openReplicated(hash)
	}
	return rc, err
}

func (s *ClusteredChunkStore) openReplicated(hash string) (io.ReadCloser, error) {
	owners := s.replicatedOwners(hash)
	var lastErr error
	for _, id := range owners {
		rc, err := s.openFrom(id, hash)
		if err == nil {
			return rc, nil
		}
		if errors.Is(err, storage.ErrChunkNotFound) {
			lastErr = err
			continue
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = storage.ErrChunkNotFound
	}
	return nil, lastErr
}

func (s *ClusteredChunkStore) openErasureCoded(hash string) (io.ReadCloser, error) {
	owners := s.owners(hash)
	if len(owners) < s.ec.Data() {
		return nil, fmt.Errorf("cluster: ec needs %d owners for read, have %d", s.ec.Data(), len(owners))
	}

	shards := make([][]byte, s.ec.Total())
	have, missed := 0, 0
	for i := 0; i < s.ec.Total() && i < len(owners) && have < s.ec.Data() && missed <= s.ec.Parity(); i++ {
		rc, err := s.openFrom(owners[i], ec.ShardKey(hash, i))
		if err != nil {
			missed++
			continue
		}
		data, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			missed++
			continue
		}
		shards[i] = data
		have++
	}

	if have < s.ec.Data() {
		return nil, storage.ErrChunkNotFound
	}

	payload, err := s.ec.Decode(shards)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(payload)), nil
}

func (s *ClusteredChunkStore) openFrom(id NodeID, hash string) (io.ReadCloser, error) {
	if id == s.cl.Self() {
		return s.local.OpenRaw(hash)
	}

	ctx, cancel := context.WithTimeout(context.Background(), chunkRPCTimeout)
	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		cancel()
		return nil, err
	}

	stream, err := cli.GetChunk(ctx, &rpc.ChunkRef{Hash: hash})
	if err != nil {
		cancel()
		return nil, err
	}

	var buf bytes.Buffer
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			cancel()
			return nil, err
		}
		if len(msg.Payload) > 0 {
			buf.Write(msg.Payload)
		}
		if msg.Last {
			break
		}
	}
	cancel()
	if buf.Len() == 0 {
		return nil, storage.ErrChunkNotFound
	}
	return io.NopCloser(&buf), nil
}

func (s *ClusteredChunkStore) Exists(hash string) (bool, error) {
	if s.ec != nil && s.erasureCodedExists(hash) {
		return true, nil
	}
	return s.replicatedExists(hash), nil
}

func (s *ClusteredChunkStore) erasureCodedExists(hash string) bool {
	owners := s.owners(hash)
	present := 0
	for i := 0; i < s.ec.Total() && i < len(owners) && present < s.ec.Data(); i++ {
		ok, err := s.existsAt(owners[i], ec.ShardKey(hash, i))
		if err == nil && ok {
			present++
		}
	}
	return present >= s.ec.Data()
}

func (s *ClusteredChunkStore) replicatedExists(hash string) bool {
	for _, id := range s.replicatedOwners(hash) {
		ok, err := s.existsAt(id, hash)
		if err != nil {
			continue
		}
		if ok {
			return true
		}
	}
	return false
}

func (s *ClusteredChunkStore) existsAt(id NodeID, hash string) (bool, error) {
	if id == s.cl.Self() {
		return s.local.Exists(hash)
	}
	ctx, cancel := context.WithTimeout(context.Background(), chunkRPCTimeout)
	defer cancel()
	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return false, err
	}
	pres, err := cli.HasChunk(ctx, &rpc.ChunkRef{Hash: hash})
	if err != nil {
		return false, err
	}
	return pres.Present, nil
}

func (s *ClusteredChunkStore) Delete(hash string) error {
	if s.ec != nil {
		owners := s.owners(hash)
		for i := 0; i < s.ec.Total() && i < len(owners); i++ {
			s.deleteAt(owners[i], ec.ShardKey(hash, i))
		}
	}

	for _, id := range s.replicatedOwners(hash) {
		s.deleteAt(id, hash)
	}
	return nil
}

func (s *ClusteredChunkStore) deleteAt(id NodeID, key string) {
	if id == s.cl.Self() {
		_ = s.local.Delete(key)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), chunkRPCTimeout)
	defer cancel()
	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return
	}
	_, _ = cli.DeleteChunkReplica(ctx, &rpc.ChunkRef{Hash: key})
}
