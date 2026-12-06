package cluster

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/storage/ec"
)

type AntiEntropyStats struct {
	Scanned       int
	Pulled        int
	Reconstructed int
	Deleted       int
	Errors        int
	StartedAt     time.Time
	EndedAt       time.Time
}

func (r *Runtime) RunAntiEntropy(ctx context.Context) (stats AntiEntropyStats, err error) {
	stats.StartedAt = time.Now()
	defer func() { stats.EndedAt = time.Now() }()

	if r == nil || r.Cluster == nil {
		return stats, nil
	}
	if r.backup.deletesHeld() {
		return stats, errBackupHoldsDeletes
	}

	db := database.LocalStore()
	if db == nil {
		return stats, nil
	}

	view := r.Cluster.View()
	hasAlivePeer := false
	for id, ns := range view.Nodes {
		if id != r.Cluster.Self() && ns.Status == StatusActive {
			hasAlivePeer = true
			break
		}
	}
	if !hasAlivePeer {
		return stats, nil
	}

	seen := map[string]struct{}{}
	hashes := make([]string, 0, 256)

	metaIt, err := db.NewIteratorWithPrefix([]byte("metadata:"))
	if err != nil {
		return stats, err
	}
	for metaIt.First(); metaIt.Valid(); metaIt.Next() {
		m, err := storage.DecodeMetadata(metaIt.Value())
		if err != nil {
			continue
		}
		for _, h := range m.ChunkHashes {
			if _, ok := seen[h]; ok {
				continue
			}
			seen[h] = struct{}{}
			hashes = append(hashes, h)
		}
	}
	if err := metaIt.Close(); err != nil {
		return stats, err
	}

	if err := storage.ForEachLocalChunkHash(func(h string) {
		if _, ok := seen[h]; ok {
			return
		}
		seen[h] = struct{}{}
		hashes = append(hashes, h)
	}); err != nil {
		return stats, err
	}

	geometry := r.Cluster.Geometry()
	earlier := r.Cluster.pastGeometries()
	var enc *ec.Encoder
	if geometry.Enabled() {
		if enc, err = encoderFor(geometry); err != nil {
			return stats, err
		}
	}

	for _, hash := range hashes {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		stats.Scanned++

		for _, past := range earlier {
			r.reencodeEarlierShards(ctx, hash, past, &stats)
		}
		if geometry.Enabled() {
			r.antiEntropyECChunk(ctx, hash, geometry, enc, &stats)
		} else {
			r.antiEntropyReplicatedChunk(ctx, hash, &stats)
		}
	}
	return stats, nil
}

func (r *Runtime) antiEntropyReplicatedChunk(ctx context.Context, hash string, stats *AntiEntropyStats) {
	owners := r.Cluster.ChunkOwners(hash, chunkRF)
	if len(owners) == 0 {
		return
	}

	selfOwner := false
	for _, o := range owners {
		if o == r.Cluster.Self() {
			selfOwner = true
			break
		}
	}

	existsLocal, err := (storage.LocalChunkStore{}).Exists(hash)
	if err != nil {
		stats.Errors++
		return
	}

	switch {
	case selfOwner && !existsLocal:
		if r.pullChunkFromOwners(ctx, hash, owners) {
			stats.Pulled++
		} else {
			stats.Errors++
		}
	case !selfOwner && existsLocal:
		if len(owners) < min(chunkRF, r.Cluster.placementNodeCount()) {
			stats.Errors++
			return
		}
		if !r.handOffChunkToOwners(ctx, hash, owners) {
			stats.Errors++
			return
		}
		if err := (storage.LocalChunkStore{}).Delete(hash); err != nil {
			stats.Errors++
			return
		}
		stats.Deleted++
	}
}

func (r *Runtime) antiEntropyECChunk(ctx context.Context, hash string, geometry ECGeometry, enc *ec.Encoder, stats *AntiEntropyStats) {
	var local storage.LocalChunkStore
	self := r.Cluster.Self()

	owners := r.Cluster.ChunkOwnersStable(hash, enc.Total())
	if len(owners) < enc.Total() {
		stats.Errors++
		return
	}

	if hasWholeChunk, err := local.Exists(hash); err == nil && hasWholeChunk {
		r.convertWholeChunkToShards(ctx, hash, geometry, owners, enc, stats)
		return
	}

	myShards := map[int]struct{}{}
	for i, o := range owners {
		if o == self {
			myShards[i] = struct{}{}
		}
	}

	for i := 0; i < enc.Total(); i++ {
		if _, mine := myShards[i]; mine {
			continue
		}
		key := r.Cluster.shardKey(geometry, hash, i)
		existsLocal, err := local.Exists(key)
		if err != nil {
			stats.Errors++
			continue
		}
		if !existsLocal {
			continue
		}
		owner := owners[i]
		if r.verifyChunkOnOwners(ctx, key, []NodeID{owner}) {
			_ = local.Delete(key)
			stats.Deleted++
			continue
		}
		rc, err := local.OpenRaw(key)
		if err != nil {
			stats.Errors++
			continue
		}
		data, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			stats.Errors++
			continue
		}
		if r.pushShardTo(ctx, owner, key, data) {
			_ = local.Delete(key)
			stats.Deleted++
		} else {
			stats.Errors++
		}
	}

	if len(myShards) == 0 {
		return
	}

	missing := []int{}
	for i := range myShards {
		key := r.Cluster.shardKey(geometry, hash, i)
		existsLocal, err := local.Exists(key)
		if err != nil {
			stats.Errors++
			continue
		}
		if !existsLocal {
			missing = append(missing, i)
		}
	}
	if len(missing) == 0 {
		return
	}

	unrepaired := []int{}
	for _, i := range missing {
		key := r.Cluster.shardKey(geometry, hash, i)
		owner := owners[i]
		if owner == self {
			unrepaired = append(unrepaired, i)
			continue
		}
		if r.pullChunkFromOwners(ctx, key, []NodeID{owner}) {
			stats.Pulled++
		} else {
			unrepaired = append(unrepaired, i)
		}
	}

	if len(unrepaired) == 0 {
		return
	}

	shards := r.collectECShards(ctx, hash, geometry, owners, enc, unrepaired)
	if err := enc.Reconstruct(shards); err != nil {
		stats.Errors += len(unrepaired)
		return
	}
	for _, i := range unrepaired {
		if shards[i] == nil {
			stats.Errors++
			continue
		}
		if err := local.PutRaw(r.Cluster.shardKey(geometry, hash, i), shards[i]); err != nil {
			stats.Errors++
			continue
		}
		stats.Reconstructed++
	}
}

func (r *Runtime) convertWholeChunkToShards(ctx context.Context, hash string, geometry ECGeometry, owners []NodeID, enc *ec.Encoder, stats *AntiEntropyStats) {
	view := r.Cluster.View()

	missing := r.missingShards(ctx, hash, geometry, owners, view, enc)
	if len(missing) == 0 {
		r.dropWholeChunk(hash, stats)
		return
	}

	shards, err := encodeLocalWholeChunk(hash, enc)
	if err != nil {
		stats.Errors++
		return
	}

	if r.placeShards(ctx, hash, geometry, owners, view, shards, missing, stats) {
		r.dropWholeChunk(hash, stats)
	}
}

// placeShards writes the missing shards of hash to their owners and reports whether all of them
// were stored.
func (r *Runtime) placeShards(ctx context.Context, hash string, geometry ECGeometry, owners []NodeID, view View, shards [][]byte, missing []int, stats *AntiEntropyStats) bool {
	var local storage.LocalChunkStore

	placed := true
	for _, i := range missing {
		key := r.Cluster.shardKey(geometry, hash, i)

		if owners[i] == r.Cluster.Self() {
			if err := local.PutRaw(key, shards[i]); err != nil {
				placed = false
				stats.Errors++
				continue
			}
			stats.Reconstructed++
			continue
		}

		if view.Nodes[owners[i]].Status != StatusActive || !r.pushShardTo(ctx, owners[i], key, shards[i]) {
			placed = false
			stats.Errors++
			continue
		}
		stats.Reconstructed++
	}
	return placed
}

// reencodeEarlierShards stores again in the current geometry a chunk this node holds shards of
// from an earlier one, and drops those shards once the current owners hold the chunk.
func (r *Runtime) reencodeEarlierShards(ctx context.Context, hash string, earlier ECGeometry, stats *AntiEntropyStats) {
	var local storage.LocalChunkStore

	var held []string
	for i := range earlier.Total() {
		key := r.Cluster.shardKey(earlier, hash, i)
		if ok, err := local.Exists(key); err == nil && ok {
			held = append(held, key)
		}
	}
	if len(held) == 0 {
		return
	}

	if !r.storeInCurrentGeometry(ctx, hash, stats) {
		stats.Errors++
		return
	}
	for _, key := range held {
		if err := local.Delete(key); err != nil {
			stats.Errors++
			continue
		}
		stats.Deleted++
	}
}

// storeInCurrentGeometry reports whether every owner of hash in the current geometry holds its
// copy or shard, first writing the ones they lack from the chunk read in any geometry.
func (r *Runtime) storeInCurrentGeometry(ctx context.Context, hash string, stats *AntiEntropyStats) bool {
	geometry := r.Cluster.Geometry()
	if !geometry.Enabled() {
		return r.storeReplicated(ctx, hash)
	}

	enc, err := encoderFor(geometry)
	if err != nil {
		return false
	}
	owners := r.Cluster.ChunkOwnersStable(hash, enc.Total())
	if len(owners) < enc.Total() {
		return false
	}
	view := r.Cluster.View()
	missing := r.missingShards(ctx, hash, geometry, owners, view, enc)
	if len(missing) == 0 {
		return true
	}

	payload, err := r.readChunkAnywhere(hash)
	if err != nil {
		return false
	}
	shards, err := enc.Encode(payload)
	if err != nil {
		return false
	}
	return r.placeShards(ctx, hash, geometry, owners, view, shards, missing, stats)
}

func (r *Runtime) storeReplicated(ctx context.Context, hash string) bool {
	var local storage.LocalChunkStore

	owners := r.Cluster.ChunkOwners(hash, chunkRF)
	if len(owners) < min(chunkRF, r.Cluster.placementNodeCount()) {
		return false
	}

	var payload []byte
	for _, owner := range owners {
		self := owner == r.Cluster.Self()
		if self {
			if ok, err := local.Exists(hash); err == nil && ok {
				continue
			}
		} else if r.verifyChunkOnOwners(ctx, hash, []NodeID{owner}) {
			continue
		}

		if payload == nil {
			data, err := r.readChunkAnywhere(hash)
			if err != nil {
				return false
			}
			payload = data
		}
		if self {
			if err := local.PutRaw(hash, payload); err != nil {
				return false
			}
			continue
		}
		if !r.pushShardTo(ctx, owner, hash, payload) {
			return false
		}
	}
	return true
}

func (r *Runtime) readChunkAnywhere(hash string) ([]byte, error) {
	return NewClusteredChunkStore(r.Cluster, r.Pool).readStored(hash)
}

func (r *Runtime) missingShards(ctx context.Context, hash string, geometry ECGeometry, owners []NodeID, view View, enc *ec.Encoder) []int {
	var local storage.LocalChunkStore

	var missing []int
	for i := 0; i < enc.Total(); i++ {
		key := r.Cluster.shardKey(geometry, hash, i)

		if owners[i] == r.Cluster.Self() {
			if ok, err := local.Exists(key); err != nil || !ok {
				missing = append(missing, i)
			}
			continue
		}

		if view.Nodes[owners[i]].Status != StatusActive || !r.verifyChunkOnOwners(ctx, key, []NodeID{owners[i]}) {
			missing = append(missing, i)
		}
	}
	return missing
}

func (r *Runtime) dropWholeChunk(hash string, stats *AntiEntropyStats) {
	if err := (storage.LocalChunkStore{}).Delete(hash); err != nil {
		stats.Errors++
		return
	}
	stats.Deleted++
}

func encodeLocalWholeChunk(hash string, enc *ec.Encoder) ([][]byte, error) {
	payload, err := readVerifiedLocalChunk(hash)
	if err != nil {
		return nil, err
	}

	return enc.Encode(payload)
}

func (r *Runtime) collectECShards(ctx context.Context, hash string, geometry ECGeometry, owners []NodeID, enc *ec.Encoder, skipLocal []int) [][]byte {
	var local storage.LocalChunkStore
	self := r.Cluster.Self()
	skip := map[int]struct{}{}
	for _, i := range skipLocal {
		skip[i] = struct{}{}
	}

	shards := make([][]byte, enc.Total())
	have := 0
	for i := 0; i < enc.Total() && have < enc.Total(); i++ {
		key := r.Cluster.shardKey(geometry, hash, i)
		owner := owners[i]
		if owner == self {
			if _, miss := skip[i]; miss {
				continue
			}
			rc, err := local.OpenRaw(key)
			if err != nil {
				continue
			}
			data, rerr := io.ReadAll(rc)
			_ = rc.Close()
			if rerr != nil {
				continue
			}
			shards[i] = data
			have++
			continue
		}
		data, ok := r.pullShardBytes(ctx, owner, key)
		if !ok {
			continue
		}
		shards[i] = data
		have++
	}
	return shards
}

func (r *Runtime) pullShardBytes(ctx context.Context, owner NodeID, key string) ([]byte, bool) {
	cctx, cancel := context.WithTimeout(ctx, chunkRPCTimeout)
	defer cancel()
	cli, err := r.Pool.Client(cctx, owner)
	if err != nil {
		return nil, false
	}
	stream, err := cli.GetChunk(cctx, &rpc.ChunkRef{Hash: key})
	if err != nil {
		return nil, false
	}
	defer func() { _ = stream.Close() }()
	var buf bytes.Buffer
	for {
		msg, rerr := stream.Recv()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, false
		}
		if len(msg.Payload) > 0 {
			buf.Write(msg.Payload)
		}
		if msg.Last {
			break
		}
	}
	if buf.Len() == 0 {
		return nil, false
	}
	return buf.Bytes(), true
}

func (r *Runtime) pushShardTo(ctx context.Context, owner NodeID, key string, payload []byte) bool {
	if owner == r.Cluster.Self() {
		return false
	}
	cctx, cancel := context.WithTimeout(ctx, chunkRPCTimeout)
	defer cancel()
	cli, err := r.Pool.Client(cctx, owner)
	if err != nil {
		return false
	}
	stream, err := cli.PutChunk(cctx)
	if err != nil {
		return false
	}
	defer func() { _ = stream.Close() }()
	const frame = 256 * 1024
	for off := 0; off < len(payload); off += frame {
		end := off + frame
		if end > len(payload) {
			end = len(payload)
		}
		last := end == len(payload)
		if err := stream.Send(&rpc.ChunkData{Hash: key, Payload: payload[off:end], Last: last}); err != nil {
			return false
		}
	}
	if len(payload) == 0 {
		if err := stream.Send(&rpc.ChunkData{Hash: key, Last: true}); err != nil {
			return false
		}
	}
	ack, err := stream.CloseAndRecv()
	if err != nil {
		return false
	}
	return ack.Stored
}

func (r *Runtime) pullChunkFromOwners(ctx context.Context, hash string, owners []NodeID) bool {
	for _, id := range owners {
		if id == r.Cluster.Self() {
			continue
		}
		data, ok := r.pullShardBytes(ctx, id, hash)
		if !ok {
			continue
		}
		var local storage.LocalChunkStore
		if err := local.PutRaw(hash, data); err != nil {
			continue
		}
		return true
	}
	return false
}

func (r *Runtime) handOffChunkToOwners(ctx context.Context, hash string, owners []NodeID) bool {
	var payload []byte
	for _, owner := range owners {
		if owner == r.Cluster.Self() {
			continue
		}
		if r.verifyChunkOnOwners(ctx, hash, []NodeID{owner}) {
			continue
		}

		if payload == nil {
			data, err := readVerifiedLocalChunk(hash)
			if err != nil {
				return false
			}
			payload = data
		}
		if !r.pushShardTo(ctx, owner, hash, payload) {
			return false
		}
	}
	return true
}

func readVerifiedLocalChunk(hash string) ([]byte, error) {
	rc, err := (storage.LocalChunkStore{}).OpenRaw(hash)
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	payload, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read chunk %s: %w", hash, err)
	}

	if !storage.VerifyStoredChunk(hash, payload) {
		return nil, fmt.Errorf("chunk %s fails its integrity check", hash)
	}
	return payload, nil
}

func (r *Runtime) verifyChunkOnOwners(ctx context.Context, hash string, owners []NodeID) bool {
	for _, id := range owners {
		if id == r.Cluster.Self() {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, metadataRPCWait)
		cli, err := r.Pool.Client(cctx, id)
		if err != nil {
			cancel()
			continue
		}
		pres, err := cli.HasChunk(cctx, &rpc.ChunkRef{Hash: hash})
		cancel()
		if err == nil && pres.Present {
			return true
		}
	}
	return false
}

func (r *Runtime) StartAntiEntropy(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Hour
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = r.RunAntiEntropy(ctx)
		}
	}
}
