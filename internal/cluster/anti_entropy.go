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

	if r.Cluster.ECEnabled() {
		enc, err := ec.NewEncoder(r.Cluster.ECData(), r.Cluster.ECParity())
		if err != nil {
			return stats, err
		}
		for _, hash := range hashes {
			if ctx.Err() != nil {
				return stats, ctx.Err()
			}
			stats.Scanned++
			r.antiEntropyECChunk(ctx, hash, enc, &stats)
		}
		return stats, nil
	}

	for _, hash := range hashes {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		stats.Scanned++

		owners := r.Cluster.ChunkOwners(hash, chunkRF)
		if len(owners) == 0 {
			continue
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
			continue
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
				continue
			}
			if !r.handOffChunkToOwners(ctx, hash, owners) {
				stats.Errors++
				continue
			}
			if err := (storage.LocalChunkStore{}).Delete(hash); err != nil {
				stats.Errors++
				continue
			}
			stats.Deleted++
		}
	}

	return stats, nil
}

func (r *Runtime) antiEntropyECChunk(ctx context.Context, hash string, enc *ec.Encoder, stats *AntiEntropyStats) {
	var local storage.LocalChunkStore
	self := r.Cluster.Self()

	owners := r.Cluster.ChunkOwnersStable(hash, enc.Total())
	if len(owners) < enc.Total() {
		stats.Errors++
		return
	}

	if hasWholeChunk, err := local.Exists(hash); err == nil && hasWholeChunk {
		r.convertWholeChunkToShards(ctx, hash, owners, enc, stats)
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
		key := ec.ShardKey(hash, i)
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
		key := ec.ShardKey(hash, i)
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
		key := ec.ShardKey(hash, i)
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

	shards := r.collectECShards(ctx, hash, owners, enc, unrepaired)
	if err := enc.Reconstruct(shards); err != nil {
		stats.Errors += len(unrepaired)
		return
	}
	for _, i := range unrepaired {
		if shards[i] == nil {
			stats.Errors++
			continue
		}
		if err := local.PutRaw(ec.ShardKey(hash, i), shards[i]); err != nil {
			stats.Errors++
			continue
		}
		stats.Reconstructed++
	}
}

func (r *Runtime) convertWholeChunkToShards(ctx context.Context, hash string, owners []NodeID, enc *ec.Encoder, stats *AntiEntropyStats) {
	var local storage.LocalChunkStore
	view := r.Cluster.View()

	missing := r.missingShards(ctx, hash, owners, view, enc)
	if len(missing) == 0 {
		r.dropWholeChunk(hash, stats)
		return
	}

	shards, err := encodeLocalWholeChunk(hash, enc)
	if err != nil {
		stats.Errors++
		return
	}

	placed := true
	for _, i := range missing {
		key := ec.ShardKey(hash, i)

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

	if placed {
		r.dropWholeChunk(hash, stats)
	}
}

func (r *Runtime) missingShards(ctx context.Context, hash string, owners []NodeID, view View, enc *ec.Encoder) []int {
	var local storage.LocalChunkStore

	var missing []int
	for i := 0; i < enc.Total(); i++ {
		key := ec.ShardKey(hash, i)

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

func (r *Runtime) collectECShards(ctx context.Context, hash string, owners []NodeID, enc *ec.Encoder, skipLocal []int) [][]byte {
	var local storage.LocalChunkStore
	self := r.Cluster.Self()
	skip := map[int]struct{}{}
	for _, i := range skipLocal {
		skip[i] = struct{}{}
	}

	shards := make([][]byte, enc.Total())
	have := 0
	for i := 0; i < enc.Total() && have < enc.Total(); i++ {
		key := ec.ShardKey(hash, i)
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
