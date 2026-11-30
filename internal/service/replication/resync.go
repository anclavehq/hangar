package replication

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
)

var resyncBatchVersions = 256

type resyncState struct {
	Cursor     []byte `json:"cursor,omitempty"`
	Scanned    uint64 `json:"scanned"`
	Sent       uint64 `json:"sent"`
	Failed     uint64 `json:"failed"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at,omitempty"`
	Done       bool   `json:"done"`
}

var resyncStoreMu sync.Mutex

func loadResyncStates(bucketName string) (map[string]resyncState, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	raw, err := db.Get(bucket.ReplicationResyncKey(bucketName))
	if errors.Is(err, pebble.ErrNotFound) {
		return map[string]resyncState{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load resync progress of %s: %w", bucketName, err)
	}

	states := map[string]resyncState{}
	if err := json.Unmarshal(raw, &states); err != nil {
		return nil, fmt.Errorf("decode resync progress of %s: %w", bucketName, err)
	}
	return states, nil
}

func updateResyncState(bucketName, targetID string, update func(states map[string]resyncState)) error {
	resyncStoreMu.Lock()
	defer resyncStoreMu.Unlock()

	states, err := loadResyncStates(bucketName)
	if err != nil {
		return err
	}
	update(states)

	db := database.LocalStore()
	if len(states) == 0 {
		if err := db.Delete(bucket.ReplicationResyncKey(bucketName)); err != nil {
			return fmt.Errorf("drop resync progress of %s: %w", bucketName, err)
		}
		return nil
	}

	raw, err := json.Marshal(states)
	if err != nil {
		return fmt.Errorf("encode resync progress of %s: %w", bucketName, err)
	}
	if err := db.Put(bucket.ReplicationResyncKey(bucketName), raw); err != nil {
		return fmt.Errorf("store resync progress of %s to %s: %w", bucketName, targetID, err)
	}
	return nil
}

func saveResyncState(bucketName, targetID string, state resyncState) error {
	return updateResyncState(bucketName, targetID, func(states map[string]resyncState) { states[targetID] = state })
}

func forgetResync(bucketName, targetID string) error {
	if _, err := bucket.GetBucket(bucketName); errors.Is(err, bucket.ErrBucketNotFound) {
		return nil
	}
	return updateResyncState(bucketName, targetID, func(states map[string]resyncState) { delete(states, targetID) })
}

func resyncStateOf(bucketName, targetID string) (resyncState, bool, error) {
	resyncStoreMu.Lock()
	defer resyncStoreMu.Unlock()

	states, err := loadResyncStates(bucketName)
	if err != nil {
		return resyncState{}, false, err
	}
	state, ok := states[targetID]
	return state, ok, nil
}

type resyncRunner struct {
	stream *stream

	mu         sync.Mutex
	ctx        context.Context
	cancelScan context.CancelFunc
	restart    bool
	wg         sync.WaitGroup
}

func (r *resyncRunner) resume(ctx context.Context) error {
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()

	state, ok, err := resyncStateOf(r.stream.bucket, r.stream.target.ID)
	if err != nil {
		return err
	}
	if ok && !state.Done {
		r.launch()
	}
	return nil
}

func (r *resyncRunner) request() error {
	if err := saveResyncState(r.stream.bucket, r.stream.target.ID, resyncState{StartedAt: time.Now().UnixMilli()}); err != nil {
		return err
	}
	r.launch()
	return nil
}

func (r *resyncRunner) launch() {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.ctx == nil || r.ctx.Err() != nil {
		return
	}
	if r.cancelScan != nil {
		r.restart = true
		r.cancelScan()
		return
	}

	scanCtx, cancel := context.WithCancel(r.ctx)
	r.cancelScan = cancel
	r.wg.Go(func() { r.loop(scanCtx) })
}

func (r *resyncRunner) loop(ctx context.Context) {
	err := r.stream.resyncFromCursor(ctx)
	if err != nil && ctx.Err() == nil {
		r.stream.recordError(fmt.Errorf("resync: %w", err))
		log.Warn().Err(err).Str("consumer", r.stream.name).Msg("replication resync stopped")
	}

	r.mu.Lock()
	r.cancelScan()
	r.cancelScan = nil
	restart := r.restart
	r.restart = false
	r.mu.Unlock()

	if restart {
		r.launch()
	}
}

func (r *resyncRunner) wait() {
	r.wg.Wait()
}

func (st *stream) resyncFromCursor(ctx context.Context) error {
	object.AwaitInflightCommits()

	state, ok, err := resyncStateOf(st.bucket, st.target.ID)
	if err != nil || !ok || state.Done {
		return err
	}

	cfg, err := bucket.GetReplication(st.bucket)
	if err != nil {
		return err
	}

	if err := st.awaitConnect(ctx); err != nil {
		return err
	}

	probe := &remoteProbe{}
	for ctx.Err() == nil {
		var groups [][]*storage.Metadatas
		next, err := storage.ScanObjectVersionGroups(st.bucket, state.Cursor, resyncBatchVersions, func(versions []*storage.Metadatas) {
			groups = append(groups, versions)
		})
		if err != nil {
			return err
		}

		for _, versions := range groups {
			if err := st.resyncKey(ctx, cfg, probe, versions, &state); err != nil {
				return err
			}
		}

		state.Cursor = next
		if next == nil {
			state.Done = true
			state.FinishedAt = time.Now().UnixMilli()
		}
		if err := saveResyncState(st.bucket, st.target.ID, state); err != nil {
			return err
		}
		if state.Done {
			return nil
		}
	}
	return ctx.Err()
}

type remoteProbe struct {
	foreign bool
}

func (st *stream) resyncKey(ctx context.Context, cfg bucket.ReplicationConfiguration, probe *remoteProbe, versions []*storage.Metadatas, state *resyncState) error {
	slices.SortFunc(versions, func(a, b *storage.Metadatas) int {
		return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), strings.Compare(a.VersionID, b.VersionID))
	})

	current := versions[len(versions)-1]
	for _, m := range versions {
		state.Scanned++
		if m.ReplicationStatus == object.ReplicationReplica {
			continue
		}
		rule, ok := cfg.RuleForVersion(st.target.ARN(), m)
		if !ok {
			continue
		}

		present, err := st.presentOnTarget(ctx, probe, m, m == current)
		if err != nil {
			return err
		}
		if present {
			if targetStatus(m, st.target.ARN()) != object.ReplicationCompleted {
				if err := st.markStatus(m, object.ReplicationCompleted); err != nil {
					return err
				}
			}
			continue
		}

		if err := st.send(ctx, rule, m); err != nil && ctx.Err() == nil {
			state.Failed++
			continue
		}
		state.Sent++
	}
	return ctx.Err()
}

// presentOnTarget asks the target for the source version id first. A Hangar target keeps source
// ids and answers 200 or 404; other stores reject the foreign id with 400, after which only the
// current version of each key can be compared, by key.
func (st *stream) presentOnTarget(ctx context.Context, probe *remoteProbe, m *storage.Metadatas, isCurrent bool) (bool, error) {
	if !probe.foreign {
		head, err := st.conn().headObject(ctx, m.Key, m.VersionID)
		switch status := remoteStatus(err); {
		case err == nil:
			return sameVersion(head, m), nil
		case status == http.StatusNotFound:
			return m.IsDeleteMarker && isDeleteMarkerAnswer(err), nil
		case status == http.StatusBadRequest:
			probe.foreign = true
		default:
			return false, err
		}
	}

	if !isCurrent {
		return true, nil
	}

	head, err := st.conn().headObject(ctx, m.Key, "")
	switch status := remoteStatus(err); {
	case err == nil:
		return !m.IsDeleteMarker && sameVersion(head, m), nil
	case status == http.StatusNotFound:
		return m.IsDeleteMarker, nil
	default:
		return false, err
	}
}

func sameVersion(head headResult, m *storage.Metadatas) bool {
	if head.Size != m.Size {
		return false
	}
	return m.Size > multipartThreshold || head.ETag == stripQuotes(m.ETag)
}

func stripQuotes(etag string) string {
	if len(etag) >= 2 && etag[0] == '"' && etag[len(etag)-1] == '"' {
		return etag[1 : len(etag)-1]
	}
	return etag
}
