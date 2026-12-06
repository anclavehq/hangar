package cluster

import (
	"bytes"
	"context"
	"io"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/storage/ec"
)

type DeepScrubStats struct {
	Scanned   int
	Verified  int
	Corrupt   int
	Repaired  int
	Skipped   int
	Errors    int
	StartedAt time.Time
	EndedAt   time.Time
}

func (r *Runtime) RunDeepScrub(ctx context.Context) (stats DeepScrubStats, err error) {
	stats.StartedAt = time.Now()
	defer func() { stats.EndedAt = time.Now() }()

	if r == nil || r.Cluster == nil || !r.Cluster.ECEnabled() {
		return stats, nil
	}

	db := database.LocalStore()
	if db == nil {
		return stats, nil
	}

	geometry := r.Cluster.Geometry()
	enc, err := encoderFor(geometry)
	if err != nil {
		return stats, err
	}

	seen := map[string]struct{}{}
	hashes := make([]string, 0, 256)

	metaIt, err := db.NewIteratorWithPrefix([]byte("metadata:"))
	if err != nil {
		return stats, err
	}
	for metaIt.First(); metaIt.Valid(); metaIt.Next() {
		m, jerr := storage.DecodeMetadata(metaIt.Value())
		if jerr != nil {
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

	for _, hash := range hashes {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		stats.Scanned++
		r.deepScrubChunk(ctx, hash, geometry, enc, &stats)
	}
	return stats, nil
}

func (r *Runtime) deepScrubChunk(ctx context.Context, hash string, geometry ECGeometry, enc *ec.Encoder, stats *DeepScrubStats) {
	var local storage.LocalChunkStore
	self := r.Cluster.Self()

	owners := r.Cluster.ChunkOwnersStable(hash, enc.Total())
	if len(owners) < enc.Total() {
		stats.Skipped++
		return
	}

	stored := make([][]byte, enc.Total())
	localOwned := make([]bool, enc.Total())
	have := 0
	for i := 0; i < enc.Total(); i++ {
		key := r.Cluster.shardKey(geometry, hash, i)
		if existsLocal, _ := local.Exists(key); existsLocal {
			rc, err := local.OpenRaw(key)
			if err == nil {
				data, rerr := io.ReadAll(rc)
				_ = rc.Close()
				if rerr == nil {
					stored[i] = data
					localOwned[i] = true
					have++
					continue
				}
			}
		}
		owner := owners[i]
		if owner == self {
			continue
		}
		data, ok := r.pullShardBytes(ctx, owner, key)
		if !ok {
			continue
		}
		stored[i] = data
		have++
	}

	if have < enc.Data() {
		stats.Skipped++
		return
	}

	if !storage.IsValidChunkID(hash) {
		stats.Errors++
		return
	}

	payload, found := findGoodPayload(stored, hash, enc)
	if !found {
		stats.Errors++
		return
	}
	canonical, err := enc.Encode(payload)
	if err != nil {
		stats.Errors++
		return
	}

	for i := 0; i < enc.Total(); i++ {
		if stored[i] == nil {
			continue
		}
		stats.Verified++
		if bytes.Equal(stored[i], canonical[i]) {
			continue
		}
		stats.Corrupt++
		if !localOwned[i] {
			continue
		}
		key := r.Cluster.shardKey(geometry, hash, i)
		if err := local.Delete(key); err != nil {
			stats.Errors++
			continue
		}
		if err := local.PutRaw(key, canonical[i]); err != nil {
			stats.Errors++
			continue
		}
		stats.Repaired++
	}
}

func findGoodPayload(stored [][]byte, chunkID string, enc *ec.Encoder) ([]byte, bool) {
	if payload, ok := tryDecode(stored, enc); ok {
		if storage.VerifyStoredChunk(chunkID, payload) {
			return payload, true
		}
	}

	for skip := 0; skip < enc.Total(); skip++ {
		if stored[skip] == nil {
			continue
		}
		work := make([][]byte, enc.Total())
		for i, s := range stored {
			if i == skip || s == nil {
				continue
			}
			work[i] = append([]byte(nil), s...)
		}
		payload, ok := tryDecode(work, enc)
		if !ok {
			continue
		}
		if storage.VerifyStoredChunk(chunkID, payload) {
			return payload, true
		}
	}
	return nil, false
}

func tryDecode(shards [][]byte, enc *ec.Encoder) ([]byte, bool) {
	work := make([][]byte, enc.Total())
	for i, s := range shards {
		if s == nil {
			continue
		}
		work[i] = append([]byte(nil), s...)
	}
	if err := enc.Reconstruct(work); err != nil {
		return nil, false
	}
	payload, err := enc.Decode(work)
	if err != nil {
		return nil, false
	}
	return payload, true
}
