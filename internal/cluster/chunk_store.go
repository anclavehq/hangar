package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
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

// replicatedWriteQuorum is how many copies must be durable before a chunk write is acknowledged.
// Only a cluster with a single placement node may acknowledge one copy: anywhere else a lone
// copy would be lost with the next node failure.
func (s *ClusteredChunkStore) replicatedWriteQuorum() int {
	return max(1, min(chunkRF, s.cl.placementNodeCount()))
}

// erasureCodedWriteQuorum keeps one shard beyond the minimum needed to decode, the same rule as
// the single-node drive set, so a single later failure cannot lose an acknowledged write.
func (s *ClusteredChunkStore) erasureCodedWriteQuorum() int {
	return min(s.ec.Data()+1, s.ec.Total())
}

type chunkPlacement struct {
	owner   NodeID
	key     string
	payload []byte
}

func (s *ClusteredChunkStore) PutRaw(hash string, payload []byte) error {
	if s.ec != nil {
		return s.putErasureCoded(hash, payload)
	}

	owners := s.owners(hash)
	required := s.replicatedWriteQuorum()
	if len(owners) < required {
		return quorumError(hash, len(owners), required, nil)
	}

	placements := make([]chunkPlacement, len(owners))
	for i, id := range owners {
		placements[i] = chunkPlacement{owner: id, key: hash, payload: payload}
	}

	stored, err := s.putAll(placements)
	return quorumError(hash, stored, required, err)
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

	placements := make([]chunkPlacement, len(shards))
	for i, shard := range shards {
		placements[i] = chunkPlacement{owner: owners[i], key: ec.ShardKey(hash, i), payload: shard}
	}

	stored, err := s.putAll(placements)
	return quorumError(hash, stored, s.erasureCodedWriteQuorum(), err)
}

func (s *ClusteredChunkStore) putAll(placements []chunkPlacement) (int, error) {
	errs := make([]error, len(placements))
	var wg sync.WaitGroup
	for i, placement := range placements {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = s.putAt(placement.owner, placement.key, placement.payload)
		}()
	}
	wg.Wait()

	stored := 0
	for _, err := range errs {
		if err == nil {
			stored++
		}
	}
	return stored, errors.Join(errs...)
}

func (s *ClusteredChunkStore) putAt(id NodeID, key string, payload []byte) error {
	if id == s.cl.Self() {
		return s.local.PutRaw(key, payload)
	}
	return s.putRemote(id, key, payload)
}

func quorumError(hash string, stored, required int, cause error) error {
	if stored >= required {
		return nil
	}
	return errors.Join(fmt.Errorf("chunk %s: %w: %d copies stored, %d required", hash, storage.ErrDrivesUnavailable, stored, required), cause)
}

// Reuse brings a chunk that a writer deduplicated against back to its write quorum, rewriting
// the copies or shards its owners lack, and refreshes the mtime of every copy it finds so the
// chunk counts as recently written for garbage collection.
func (s *ClusteredChunkStore) Reuse(hash string) error {
	if s.ec != nil {
		return s.reuseErasureCoded(hash)
	}
	return s.reuseReplicated(hash)
}

func (s *ClusteredChunkStore) reuseReplicated(hash string) error {
	owners := s.replicatedOwners(hash)
	required := s.replicatedWriteQuorum()
	if len(owners) < required {
		return quorumError(hash, len(owners), required, nil)
	}

	placements := make([]chunkPlacement, len(owners))
	for i, id := range owners {
		placements[i] = chunkPlacement{owner: id, key: hash}
	}

	return s.restoreQuorum(hash, placements, required, func(payload []byte) ([][]byte, error) {
		bodies := make([][]byte, len(placements))
		for i := range bodies {
			bodies[i] = payload
		}
		return bodies, nil
	})
}

func (s *ClusteredChunkStore) reuseErasureCoded(hash string) error {
	owners := s.owners(hash)
	if len(owners) < s.ec.Total() {
		return fmt.Errorf("cluster: ec needs %d owners, have %d", s.ec.Total(), len(owners))
	}

	placements := make([]chunkPlacement, s.ec.Total())
	for i := range placements {
		placements[i] = chunkPlacement{owner: owners[i], key: ec.ShardKey(hash, i)}
	}

	return s.restoreQuorum(hash, placements, s.erasureCodedWriteQuorum(), s.ec.Encode)
}

// restoreQuorum rebuilds the missing pieces from the stored chunk, not from the writer's
// payload: the same plaintext may have been stored sealed or compressed differently, and pieces
// of two encodings never read back together.
func (s *ClusteredChunkStore) restoreQuorum(hash string, placements []chunkPlacement, required int, pieces func(stored []byte) ([][]byte, error)) error {
	present := s.touchAll(placements)

	held := 0
	for _, ok := range present {
		if ok {
			held++
		}
	}
	if held >= required {
		return nil
	}

	stored, err := s.readStored(hash)
	if err != nil {
		return err
	}
	bodies, err := pieces(stored)
	if err != nil {
		return fmt.Errorf("rebuild chunk %s: %w", hash, err)
	}

	var missing []chunkPlacement
	for i, placement := range placements {
		if !present[i] {
			placement.payload = bodies[i]
			missing = append(missing, placement)
		}
	}

	written, err := s.putAll(missing)
	return quorumError(hash, held+written, required, err)
}

func (s *ClusteredChunkStore) readStored(hash string) ([]byte, error) {
	rc, err := s.OpenRaw(hash)
	if err != nil {
		return nil, fmt.Errorf("open stored chunk %s: %w", hash, err)
	}
	defer rc.Close()

	stored, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read stored chunk %s: %w", hash, err)
	}
	return stored, nil
}

func (s *ClusteredChunkStore) touchAll(placements []chunkPlacement) []bool {
	present := make([]bool, len(placements))
	var wg sync.WaitGroup
	for i, placement := range placements {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.touchAt(placement.owner, placement.key)
			present[i] = err == nil && ok
		}()
	}
	wg.Wait()
	return present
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
	return s.presentAt(id, &rpc.ChunkRef{Hash: hash})
}

func (s *ClusteredChunkStore) touchAt(id NodeID, hash string) (bool, error) {
	if id == s.cl.Self() {
		return s.local.Touch(hash)
	}
	return s.presentAt(id, &rpc.ChunkRef{Hash: hash, Touch: true})
}

func (s *ClusteredChunkStore) presentAt(id NodeID, ref *rpc.ChunkRef) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), chunkRPCTimeout)
	defer cancel()
	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return false, err
	}
	pres, err := cli.HasChunk(ctx, ref)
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
