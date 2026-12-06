package cluster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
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

	local storage.LocalChunkStore
}

func NewClusteredChunkStore(cl *Cluster, pool *ConnPool) *ClusteredChunkStore {
	return &ClusteredChunkStore{cl: cl, pool: pool}
}

func (s *ClusteredChunkStore) shardOwners(geometry ECGeometry, hash string) []NodeID {
	return s.ownersOrSelf(s.cl.ChunkOwnersStable(hash, geometry.Total()))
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
func erasureCodedWriteQuorum(enc *ec.Encoder) int {
	return min(enc.Data()+1, enc.Total())
}

type chunkPlacement struct {
	owner   NodeID
	key     string
	payload []byte
}

func (s *ClusteredChunkStore) PutRaw(hash string, payload []byte) error {
	if geometry := s.cl.Geometry(); geometry.Enabled() {
		return s.putErasureCoded(geometry, hash, payload)
	}

	owners := s.replicatedOwners(hash)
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

func (s *ClusteredChunkStore) putErasureCoded(geometry ECGeometry, hash string, payload []byte) error {
	enc, owners, err := s.erasureCodedTargets(geometry, hash)
	if err != nil {
		return err
	}
	shards, err := enc.Encode(payload)
	if err != nil {
		return err
	}

	placements := make([]chunkPlacement, len(shards))
	for i, shard := range shards {
		placements[i] = chunkPlacement{owner: owners[i], key: s.cl.shardKey(geometry, hash, i), payload: shard}
	}

	stored, err := s.putAll(placements)
	return quorumError(hash, stored, erasureCodedWriteQuorum(enc), err)
}

func (s *ClusteredChunkStore) erasureCodedTargets(geometry ECGeometry, hash string) (*ec.Encoder, []NodeID, error) {
	enc, err := encoderFor(geometry)
	if err != nil {
		return nil, nil, err
	}
	owners := s.shardOwners(geometry, hash)
	if len(owners) < enc.Total() {
		return nil, nil, fmt.Errorf("cluster: erasure coding %s needs %d owners, have %d", geometry, enc.Total(), len(owners))
	}
	return enc, owners, nil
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
	if geometry := s.cl.Geometry(); geometry.Enabled() {
		return s.reuseErasureCoded(geometry, hash)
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

func (s *ClusteredChunkStore) reuseErasureCoded(geometry ECGeometry, hash string) error {
	enc, owners, err := s.erasureCodedTargets(geometry, hash)
	if err != nil {
		return err
	}

	placements := make([]chunkPlacement, enc.Total())
	for i := range placements {
		placements[i] = chunkPlacement{owner: owners[i], key: s.cl.shardKey(geometry, hash, i)}
	}

	return s.restoreQuorum(hash, placements, erasureCodedWriteQuorum(enc), enc.Encode)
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
	if !storage.VerifyStoredChunk(hash, stored) {
		return nil, fmt.Errorf("stored chunk %s failed verification, refusing to copy it", hash)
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

	err := s.sendChunk(ctx, id, hash, payload)
	if lostConnection(ctx, err) {
		err = s.sendChunk(ctx, id, hash, payload)
	}
	return err
}

func (s *ClusteredChunkStore) sendChunk(ctx context.Context, id NodeID, hash string, payload []byte) error {
	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return err
	}

	stream, err := cli.PutChunk(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = stream.Close() }()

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

// OpenRaw reads a chunk in the current geometry, then in the earlier ones: until anti-entropy
// stores it again, a chunk written before a geometry change is only there.
func (s *ClusteredChunkStore) OpenRaw(hash string) (io.ReadCloser, error) {
	var readErr error
	for _, geometry := range s.readOrder() {
		var rc io.ReadCloser
		var err error
		if geometry.Enabled() {
			rc, err = s.openErasureCoded(geometry, hash)
		} else {
			rc, err = s.openReplicated(hash)
		}
		if err == nil {
			return rc, nil
		}
		readErr = moreTellingReadError(readErr, err)
	}
	return nil, readErr
}

// moreTellingReadError keeps a failure to read over a missing chunk, so an owner that cannot be
// reached is not reported as a lost chunk.
func moreTellingReadError(kept, next error) error {
	if kept == nil || errors.Is(kept, storage.ErrChunkNotFound) {
		return next
	}
	return kept
}

// readOrder lists the geometries a chunk may be stored in, the current one first and replication,
// which predates erasure coding on a cluster that turned it on, always included.
func (s *ClusteredChunkStore) readOrder() []ECGeometry {
	order := append([]ECGeometry{s.cl.Geometry()}, s.cl.pastGeometries()...)
	if !slices.Contains(order, ECGeometry{}) {
		order = append(order, ECGeometry{})
	}
	return order
}

// openReplicated reads a chunk from its owners, then from the other members: after a layout
// change, a chunk stays on its former owners until anti-entropy moves it.
func (s *ClusteredChunkStore) openReplicated(hash string) (io.ReadCloser, error) {
	owners := s.replicatedOwners(hash)
	var lastErr error
	for _, id := range append(owners, s.otherMembers(owners)...) {
		rc, err := s.openFrom(id, hash)
		if err == nil {
			return rc, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = storage.ErrChunkNotFound
	}
	return nil, lastErr
}

func (s *ClusteredChunkStore) otherMembers(tried []NodeID) []NodeID {
	var out []NodeID
	for _, id := range s.cl.memberIDs() {
		if !slices.Contains(tried, id) && (id == s.cl.Self() || s.cl.NodeStatus(id) == StatusActive) {
			out = append(out, id)
		}
	}
	return out
}

// openErasureCoded reads k shards from their owners. A shard its owner lacks is looked for on the
// other members, where it stays after a layout change until anti-entropy moves it.
func (s *ClusteredChunkStore) openErasureCoded(geometry ECGeometry, hash string) (io.ReadCloser, error) {
	enc, err := encoderFor(geometry)
	if err != nil {
		return nil, err
	}
	owners := s.shardOwners(geometry, hash)
	if len(owners) < enc.Data() {
		return nil, fmt.Errorf("cluster: erasure coding %s needs %d owners for read, have %d", geometry, enc.Data(), len(owners))
	}

	shards := make([][]byte, enc.Total())
	have := 0
	readShard := func(id NodeID, i int) bool {
		rc, err := s.openFrom(id, s.cl.shardKey(geometry, hash, i))
		if err != nil {
			return false
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return false
		}
		shards[i] = data
		have++
		return true
	}

	for i := 0; i < enc.Total() && i < len(owners) && have < enc.Data(); i++ {
		readShard(owners[i], i)
	}
	if have < enc.Data() {
		others := s.otherMembers(owners)
		for i := 0; i < enc.Total() && have < enc.Data(); i++ {
			if shards[i] != nil {
				continue
			}
			for _, id := range others {
				if readShard(id, i) {
					break
				}
			}
		}
	}

	if have < enc.Data() {
		return nil, storage.ErrChunkNotFound
	}

	payload, err := enc.Decode(shards)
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
	defer cancel()

	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return nil, err
	}

	stream, err := cli.GetChunk(ctx, &rpc.ChunkRef{Hash: hash})
	if err != nil {
		return nil, err
	}
	defer func() { _ = stream.Close() }()

	var buf bytes.Buffer
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if len(msg.Payload) > 0 {
			buf.Write(msg.Payload)
		}
		if msg.Last {
			break
		}
	}
	if buf.Len() == 0 {
		return nil, storage.ErrChunkNotFound
	}
	return io.NopCloser(&buf), nil
}

// Exists looks for the chunk in the current geometry only: a chunk left in an earlier one is
// stored again by the writer, and anti-entropy then drops the earlier copy.
func (s *ClusteredChunkStore) Exists(hash string) (bool, error) {
	if geometry := s.cl.Geometry(); geometry.Enabled() && s.erasureCodedExists(geometry, hash) {
		return true, nil
	}
	return s.replicatedExists(hash), nil
}

func (s *ClusteredChunkStore) erasureCodedExists(geometry ECGeometry, hash string) bool {
	owners := s.shardOwners(geometry, hash)
	present := 0
	for i := 0; i < geometry.Total() && i < len(owners) && present < geometry.Data; i++ {
		ok, err := s.existsAt(owners[i], s.cl.shardKey(geometry, hash, i))
		if err == nil && ok {
			present++
		}
	}
	return present >= geometry.Data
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
	for _, geometry := range s.readOrder() {
		owners := s.shardOwners(geometry, hash)
		for i := 0; i < geometry.Total() && i < len(owners); i++ {
			s.deleteAt(owners[i], s.cl.shardKey(geometry, hash, i))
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
