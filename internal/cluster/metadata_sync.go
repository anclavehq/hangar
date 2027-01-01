package cluster

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	metadataSyncBatch    = 512
	metadataSyncInterval = time.Hour
	metadataSyncRetry    = 30 * time.Second
)

// legacyMetadataOrigin stamps the copies written before records carried a ballot. Any write made
// since outranks them, and copies of the same record stamped on two nodes order by the time the
// object was written.
const legacyMetadataOrigin = "legacy"

type metadataSyncResult struct {
	complete bool
	dropped  int
}

// RunMetadataSync syncs object metadata at start, after each layout change, and every hour. Until
// a pass hands every record off, it tries again after 30 seconds, then twice as long each time up
// to the hour, since reads ask every member meanwhile.
func (r *Runtime) RunMetadataSync(ctx context.Context) {
	retry := metadataSyncRetry
	for {
		if err := r.SyncMetadata(ctx); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("Object metadata sync failed.")
		}

		wait := metadataSyncInterval
		if r.metadata.restoring.Load() || r.Cluster.metadataSynced.Load() < r.Cluster.LayoutVersion() {
			wait = retry
			retry = min(2*retry, metadataSyncInterval)
		} else {
			retry = metadataSyncRetry
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.metadataSyncNudge:
			timer.Stop()
			retry = metadataSyncRetry
		case <-timer.C:
		}
	}
}

func (r *Runtime) nudgeMetadataSync() {
	select {
	case r.metadataSyncNudge <- struct{}{}:
	default:
	}
}

func splitMetadataSuffix(suffix string) (string, string) {
	bucket, key, found := strings.Cut(suffix, "/")
	if !found {
		return "", suffix
	}
	return bucket, key
}

// SyncMetadata brings every copy this node holds to its owners. It sends each record to the owners
// whose copy is missing or older, and drops the copies of records this node no longer owns once
// enough owners hold them. When every record reached a write quorum of its owners, the node
// reports the layout as handed off, and reads stop asking nodes outside the owners.
//
// A node restored from a backup first checks its copies against the other owners instead: a copy
// none of them holds was deleted since the backup, and is dropped rather than sent back.
func (r *Runtime) SyncMetadata(ctx context.Context) error {
	if r == nil || r.Cluster == nil || database.LocalStore() == nil {
		return nil
	}

	version := r.Cluster.LayoutVersion()
	restoring := r.metadata.restoring.Load()
	store := NewClusteredMetadataStore(r)

	complete := true
	dropped := 0
	batch := make([]metadataRef, 0, metadataSyncBatch)
	flush := func() error {
		result, err := r.syncMetadataBatch(ctx, store, batch, restoring)
		batch = batch[:0]
		complete = complete && result.complete
		dropped += result.dropped
		return err
	}

	var syncErr error
	err := r.metadata.scan("", "", func(entry *rpc.MetadataEntry) bool {
		ref, err := r.stampedRef(entry)
		if err != nil {
			syncErr = err
			return false
		}
		batch = append(batch, ref)
		if len(batch) == metadataSyncBatch {
			syncErr = flush()
		}
		return syncErr == nil && ctx.Err() == nil
	})
	if err = errors.Join(err, syncErr, ctx.Err()); err != nil {
		return fmt.Errorf("sync object metadata: %w", err)
	}
	if err := flush(); err != nil {
		return fmt.Errorf("sync object metadata: %w", err)
	}

	if dropped > 0 {
		log.Debug().Int("dropped", dropped).Msg("Dropped object metadata copies held by their owners.")
	}
	if !complete {
		return nil
	}
	if restoring {
		if err := r.finishMetadataRestore(); err != nil {
			return err
		}
		return r.SyncMetadata(ctx)
	}
	if version != r.Cluster.LayoutVersion() {
		return nil
	}
	return r.Cluster.setMetadataSynced(version)
}

// stampedRef returns the ballot of a scanned copy. A copy written before versions existed gets
// one first, from the time the object was written, so it can be compared and handed off.
func (r *Runtime) stampedRef(entry *rpc.MetadataEntry) (metadataRef, error) {
	bucket, key := splitMetadataSuffix(entry.Key)
	ref := metadataRef{bucket: bucket, key: key, ballot: listedBallot(entry), tombstone: entry.Tombstone}
	if ref.ballot.clock != 0 {
		return ref, nil
	}

	var written time.Time
	if m, err := storage.DecodeMetadata(entry.Metadata); err == nil {
		written = time.UnixMilli(m.CreatedAt)
	} else {
		log.Warn().Err(err).Str("key", entry.Key).Msg("Undecodable object metadata stamped as the oldest copy.")
	}
	record := &rpc.MetadataRecord{
		Bucket: bucket, Key: key, Metadata: entry.Metadata,
		Clock: max(clockAt(written), 1), Origin: legacyMetadataOrigin,
	}
	if _, _, err := r.metadata.apply(record); err != nil {
		return ref, fmt.Errorf("stamp metadata %s: %w", entry.Key, err)
	}
	ref.ballot = recordBallot(record)
	return ref, nil
}

type metadataHandoff struct {
	confirmed   []int
	heldElse    []bool
	unreachable []bool
}

func (r *Runtime) syncMetadataBatch(ctx context.Context, store *ClusteredMetadataStore, refs []metadataRef, restoring bool) (metadataSyncResult, error) {
	result := metadataSyncResult{complete: true}
	if len(refs) == 0 {
		return result, nil
	}

	self := r.Cluster.Self()
	owners := make([][]NodeID, len(refs))
	byOwner := map[NodeID][]int{}
	state := metadataHandoff{
		confirmed:   make([]int, len(refs)),
		heldElse:    make([]bool, len(refs)),
		unreachable: make([]bool, len(refs)),
	}
	for i, ref := range refs {
		owners[i] = store.owners(ref.bucket, ref.key)
		for _, owner := range owners[i] {
			if owner == self {
				state.confirmed[i]++
				continue
			}
			byOwner[owner] = append(byOwner[owner], i)
		}
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	for owner, indexes := range byOwner {
		wg.Go(func() {
			answers, err := r.metadataVersionsOf(ctx, owner, refs, indexes)
			for n, i := range indexes {
				if err != nil {
					mu.Lock()
					state.unreachable[i] = true
					mu.Unlock()
					continue
				}
				confirmed, held := r.handOff(store, owner, refs[i], answers[n], restoring)
				mu.Lock()
				if confirmed {
					state.confirmed[i]++
				}
				state.heldElse[i] = state.heldElse[i] || held
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	tolerance := store.faultTolerance()
	for i, ref := range refs {
		owner := slices.Contains(owners[i], self)
		quorum := metadataWriteQuorum(len(owners[i]), tolerance)

		var drop, done bool
		switch {
		case restoring && slices.ContainsFunc(owners[i], func(id NodeID) bool { return id != self }) && !state.unreachable[i] && !state.heldElse[i]:
			drop, done = true, true
		case restoring:
			done = !state.unreachable[i]
			drop = done && !owner && state.confirmed[i] >= quorum
		default:
			done = state.confirmed[i] >= quorum
			drop = done && !owner
		}

		if drop {
			if err := r.metadata.dropCopy(ref.bucket, ref.key, ref.ballot); err != nil {
				return result, err
			}
			result.dropped++
		}
		result.complete = result.complete && done
	}
	return result, nil
}

// handOff reports whether owner holds ref or something newer once this call returns, and whether
// it holds any copy of it at all. It sends the local copy when the owner's is missing or older,
// except a tombstone to an owner holding nothing, and except from a node restored from a backup,
// whose copies may be records deleted since.
func (r *Runtime) handOff(store *ClusteredMetadataStore, owner NodeID, ref metadataRef, answer *rpc.MetadataRecord, restoring bool) (bool, bool) {
	held := answer.GetFound()
	if held && !ref.ballot.newerThan(recordBallot(answer)) {
		return true, true
	}
	if ref.tombstone && !held {
		return true, false
	}
	if restoring {
		return false, held
	}

	record, err := r.metadata.read(ref.bucket, ref.key)
	if err != nil || recordBallot(record) != ref.ballot {
		return false, held
	}
	if _, err := store.writeTo(owner, record); err != nil {
		log.Debug().Err(err).Str("owner", string(owner)).Str("bucket", ref.bucket).Str("key", ref.key).Msg("Metadata handoff failed.")
		return false, held
	}
	return true, true
}

func (r *Runtime) loadMetadataState() error {
	db := database.LocalStore()
	if db == nil {
		return nil
	}
	if err := r.Cluster.loadMetadataSynced(db); err != nil {
		return err
	}
	if err := r.Cluster.loadLegacyRefused(db); err != nil {
		return err
	}
	if err := r.metadata.leases.load(db); err != nil {
		return err
	}
	r.metadata.leases.layout = r.Cluster.LayoutVersion
	head, err := currentWALSeq(db)
	if err != nil {
		return err
	}
	walHead.Store(head)

	cut, err := readRestoreCut(db)
	if err != nil {
		return err
	}
	r.restoreCut.Store(&cut)
	restored, err := db.Exist([]byte(metadataRestoredKey))
	if err != nil {
		return fmt.Errorf("read %s: %w", metadataRestoredKey, err)
	}
	r.metadata.restoring.Store(restored)
	if restored {
		log.Warn().Msg("Object metadata was restored from a backup: this node serves none of it until the other owners confirm each record.")
	}
	return nil
}

func (r *Runtime) finishMetadataRestore() error {
	db := database.LocalStore()
	if db == nil {
		return storage.ErrDatabaseClosed
	}
	if err := db.DeleteSilent([]byte(metadataRestoredKey)); err != nil {
		return fmt.Errorf("clear %s: %w", metadataRestoredKey, err)
	}
	r.metadata.restoring.Store(false)
	log.Info().Msg("Object metadata restored from a backup is checked against the other owners: serving it again.")
	return nil
}
