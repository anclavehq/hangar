package cluster

import (
	"context"
	"fmt"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	metadataTombstoneMinAge = time.Hour
	metadataPurgeInterval   = time.Hour
	metadataPurgeBatch      = 512
)

type metadataRef struct {
	bucket    string
	key       string
	ballot    ballot
	tombstone bool
}

func (r *Runtime) RunTombstonePurge(ctx context.Context) {
	ticker := time.NewTicker(metadataPurgeInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		dropped, err := r.purgeMetadataTombstones(ctx)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to purge object metadata tombstones.")
		} else if dropped > 0 {
			log.Debug().Int("dropped", dropped).Msg("Purged object metadata tombstones every owner holds.")
		}

		dropped, err = r.purgeRecordTombstones(ctx)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to purge multipart and version record tombstones.")
		} else if dropped > 0 {
			log.Debug().Int("dropped", dropped).Msg("Purged multipart and version record tombstones every member holds.")
		}
	}
}

// purgeMetadataTombstones drops a tombstone once no owner holds an older copy of the record: each
// owner answers with this tombstone, a newer write, or nothing at all. An owner that cannot answer
// keeps the tombstone, since it may still hold the deleted record and bring it back on a read. No
// tombstone goes while a member may still hold copies of a layout it has not handed off.
func (r *Runtime) purgeMetadataTombstones(ctx context.Context) (int, error) {
	db := database.LocalStore()
	if db == nil {
		return 0, storage.ErrDatabaseClosed
	}
	if !r.Cluster.MetadataSettled() {
		return 0, nil
	}

	cutoff := clockAt(r.Cluster.cfg.NowFn().Add(-metadataTombstoneMinAge))
	store := NewClusteredMetadataStore(r)

	dropped := 0
	var batch []metadataRef
	flush := func() error {
		count, err := r.dropSettledTombstones(ctx, store, batch)
		dropped += count
		batch = batch[:0]
		return err
	}

	it, err := db.NewIteratorWithPrefix([]byte(metadataTombstonePrefix))
	if err != nil {
		return 0, fmt.Errorf("scan metadata tombstones: %w", err)
	}
	defer it.Close()

	for it.First(); it.Valid(); it.Next() {
		bucket := string(it.Value())
		key := string(it.Key()[len(metadataTombstonePrefix):])
		if bucket != "" {
			key = key[len(bucket)+1:]
		}

		record, err := r.metadata.read(bucket, key)
		if err != nil {
			return dropped, err
		}
		if !record.Tombstone || record.Clock >= cutoff {
			continue
		}

		batch = append(batch, metadataRef{bucket: bucket, key: key, ballot: recordBallot(record), tombstone: true})
		if len(batch) == metadataPurgeBatch {
			if err := flush(); err != nil {
				return dropped, err
			}
		}
	}
	if err := it.Error(); err != nil {
		return dropped, fmt.Errorf("scan metadata tombstones: %w", err)
	}
	return dropped, flush()
}

func (r *Runtime) dropSettledTombstones(ctx context.Context, store *ClusteredMetadataStore, tombstones []metadataRef) (int, error) {
	if len(tombstones) == 0 {
		return 0, nil
	}

	byOwner := map[NodeID][]int{}
	for i, t := range tombstones {
		for _, owner := range store.owners(t.bucket, t.key) {
			if owner != r.Cluster.Self() {
				byOwner[owner] = append(byOwner[owner], i)
			}
		}
	}

	settled := make([]bool, len(tombstones))
	for i := range settled {
		settled[i] = true
	}
	for owner, indexes := range byOwner {
		answers, err := r.metadataVersionsOf(ctx, owner, tombstones, indexes)
		for n, i := range indexes {
			if err != nil || !olderCopyGone(tombstones[i].ballot, answers[n]) {
				settled[i] = false
			}
		}
	}

	dropped := 0
	for i, t := range tombstones {
		if !settled[i] {
			continue
		}
		if err := r.metadata.dropCopy(t.bucket, t.key, t.ballot); err != nil {
			return dropped, err
		}
		dropped++
	}
	return dropped, nil
}

func olderCopyGone(tombstone ballot, answer *rpc.MetadataRecord) bool {
	if answer == nil {
		return false
	}
	return !answer.Found || !tombstone.newerThan(recordBallot(answer))
}

func (r *Runtime) metadataVersionsOf(ctx context.Context, owner NodeID, refs []metadataRef, indexes []int) ([]*rpc.MetadataRecord, error) {
	if r.Cluster.NodeStatus(owner) != StatusActive {
		return nil, fmt.Errorf("%s: %w", owner, ErrPeerUnavailable)
	}

	req := &rpc.MetadataKeys{Keys: make([]*rpc.MetadataKey, len(indexes))}
	if r.metadata.restoring.Load() {
		req.RestoreCut = r.currentRestoreCut()
	}
	for n, i := range indexes {
		req.Keys[n] = &rpc.MetadataKey{Bucket: refs[i].bucket, Key: refs[i].key}
	}

	rpcCtx, cancel := context.WithTimeout(ctx, metadataRPCWait)
	defer cancel()

	cli, err := r.Pool.Client(rpcCtx, owner)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", owner, err)
	}
	resp, err := cli.MetadataVersions(rpcCtx, req)
	if err != nil {
		return nil, fmt.Errorf("read metadata versions from %s: %w", owner, err)
	}
	if len(resp.Records) != len(indexes) {
		return nil, fmt.Errorf("%s answered %d metadata versions for %d keys", owner, len(resp.Records), len(indexes))
	}
	return resp.Records, nil
}
