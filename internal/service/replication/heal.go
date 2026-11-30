package replication

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

const (
	defaultHealInterval = 15 * time.Minute
	defaultHealGrace    = 5 * time.Minute
	maxHealRetryDelay   = 24 * time.Hour
)

var (
	healBatchVersions = 256
	healScanBudget    = 100_000
	healSendBudget    = 1_000
)

type HealStatus struct {
	LastPassAt *time.Time `json:"last_pass_at,omitempty"`
	Scanned    uint64     `json:"scanned"`
	Resent     uint64     `json:"resent"`
}

type healStats struct {
	mu         sync.Mutex
	lastPassAt time.Time
	scanned    uint64
	resent     uint64
}

func (h *healStats) record(at time.Time, scanned, resent int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastPassAt = at
	h.scanned = uint64(scanned)
	h.resent += uint64(resent)
}

func (h *healStats) status() HealStatus {
	h.mu.Lock()
	defer h.mu.Unlock()

	out := HealStatus{Scanned: h.scanned, Resent: h.resent}
	if !h.lastPassAt.IsZero() {
		at := h.lastPassAt.UTC()
		out.LastPassAt = &at
	}
	return out
}

// healRetryAt spaces the heal attempts of a failing version: the grace period doubles with each
// attempt, up to a day, so a version the target keeps rejecting is not resent on every pass.
func (s *Service) healRetryAt(attempts int64) time.Time {
	delay := s.cfg.HealGrace
	for i := int64(1); i < attempts && delay < maxHealRetryDelay; i++ {
		delay *= 2
	}
	return s.cfg.Now().Add(min(delay, maxHealRetryDelay))
}

func (st *stream) healLoop(ctx context.Context) {
	ticker := time.NewTicker(st.svc.cfg.HealInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		if err := st.healPass(ctx); err != nil && ctx.Err() == nil {
			st.recordError(fmt.Errorf("heal: %w", err))
			log.Warn().Err(err).Str("consumer", st.name).Msg("replication heal pass stopped")
		}
	}
}

type healBudget struct {
	scanned int
	resent  int
}

func (b *healBudget) left() bool {
	return b.scanned < healScanBudget && b.resent < healSendBudget
}

// healPass resends the deletions and versions this target has not acknowledged once they are past
// their grace period or retry time: events dropped by the queue limit or lost to a rejected send
// end up here. Each pass scans a bounded number of records and resumes from cursors kept on disk.
func (st *stream) healPass(ctx context.Context) error {
	cfg, err := bucket.GetReplication(st.bucket)
	if errors.Is(err, bucket.ErrReplicationNotFound) {
		return nil
	}
	if err != nil {
		return err
	}

	now := st.svc.cfg.Now()
	var budget healBudget
	if err := st.healVersionDeletes(ctx, cfg, now, &budget); err != nil {
		return err
	}
	if err := st.healVersions(ctx, cfg, now, &budget); err != nil {
		return err
	}

	st.heal.record(now, budget.scanned, budget.resent)
	return ctx.Err()
}

func (st *stream) healVersions(ctx context.Context, cfg bucket.ReplicationConfiguration, now time.Time, budget *healBudget) error {
	cursor, err := loadHealCursor(st.bucket, st.target.ID)
	if err != nil {
		return err
	}

	for budget.left() && ctx.Err() == nil {
		var due []*storage.Metadatas
		next, err := storage.ScanObjectVersionGroups(st.bucket, cursor, healBatchVersions, func(versions []*storage.Metadatas) {
			slices.SortFunc(versions, func(a, b *storage.Metadatas) int {
				return cmp.Or(cmp.Compare(a.CreatedAt, b.CreatedAt), strings.Compare(a.VersionID, b.VersionID))
			})
			for _, m := range versions {
				budget.scanned++
				if st.healDue(m, now) {
					due = append(due, m)
				}
			}
		})
		if err != nil {
			return err
		}

		for _, m := range due {
			sent, err := st.healVersion(ctx, cfg, m, now)
			if err != nil {
				return err
			}
			if sent {
				budget.resent++
			}
		}

		cursor = next
		if err := saveHealCursor(st.bucket, st.target.ID, cursor); err != nil {
			return err
		}
		if next == nil {
			break
		}
	}
	return nil
}

func (st *stream) healDue(m *storage.Metadatas, now time.Time) bool {
	if m.ReplicationStatus == object.ReplicationReplica || m.SSEAlgorithm == object.SSEAlgoC {
		return false
	}

	arn := st.target.ARN()
	for _, state := range m.ReplicationStates {
		if state.Target != arn {
			continue
		}
		if state.Status != object.ReplicationPending && state.Status != object.ReplicationFailed {
			return false
		}
		if state.RetryAt > 0 {
			return now.UnixMilli() >= state.RetryAt
		}
		return now.UnixMilli()-m.CreatedAt >= st.svc.cfg.HealGrace.Milliseconds()
	}
	return false
}

func (st *stream) healVersion(ctx context.Context, cfg bucket.ReplicationConfiguration, scanned *storage.Metadatas, now time.Time) (bool, error) {
	if !st.waitWhileSaturated(ctx) {
		return false, ctx.Err()
	}
	if err := st.awaitConnect(ctx); err != nil {
		return false, err
	}

	m, err := object.GetVersionMetadata(st.bucket, scanned.Key, scanned.VersionID)
	if errors.Is(err, storage.ErrVersionNotFound) || errors.Is(err, storage.ErrMetadataNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load %s/%s@%s: %w", st.bucket, scanned.Key, scanned.VersionID, err)
	}
	if !st.healDue(m, now) {
		return false, nil
	}

	rule, ok := cfg.RuleForVersion(st.target.ARN(), m)
	if !ok {
		return false, nil
	}

	err = st.healSend(ctx, rule, m)
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.Is(err, errTargetDown):
		return false, err
	}
	return true, nil
}

func (st *stream) waitWhileSaturated(ctx context.Context) bool {
	saturated := st.svc.cfg.Saturated
	for delay := st.svc.firstBackoff(); saturated != nil && saturated(); delay = st.svc.nextBackoff(delay) {
		if !sleepContext(ctx, delay) {
			return false
		}
	}
	return ctx.Err() == nil
}

var healStoreMu sync.Mutex

func loadHealCursors(bucketName string) (map[string][]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	raw, err := db.Get(bucket.ReplicationHealKey(bucketName))
	if errors.Is(err, pebble.ErrNotFound) {
		return map[string][]byte{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load heal cursor of %s: %w", bucketName, err)
	}

	cursors := map[string][]byte{}
	if err := json.Unmarshal(raw, &cursors); err != nil {
		return nil, fmt.Errorf("decode heal cursor of %s: %w", bucketName, err)
	}
	return cursors, nil
}

func loadHealCursor(bucketName, targetID string) ([]byte, error) {
	healStoreMu.Lock()
	defer healStoreMu.Unlock()

	cursors, err := loadHealCursors(bucketName)
	if err != nil {
		return nil, err
	}
	return cursors[targetID], nil
}

func saveHealCursor(bucketName, targetID string, cursor []byte) error {
	healStoreMu.Lock()
	defer healStoreMu.Unlock()

	cursors, err := loadHealCursors(bucketName)
	if err != nil {
		return err
	}
	if cursor == nil {
		delete(cursors, targetID)
	} else {
		cursors[targetID] = cursor
	}

	db := database.LocalStore()
	if len(cursors) == 0 {
		if err := db.Delete(bucket.ReplicationHealKey(bucketName)); err != nil {
			return fmt.Errorf("drop heal cursor of %s: %w", bucketName, err)
		}
		return nil
	}

	raw, err := json.Marshal(cursors)
	if err != nil {
		return fmt.Errorf("encode heal cursor of %s: %w", bucketName, err)
	}
	if err := db.Put(bucket.ReplicationHealKey(bucketName), raw); err != nil {
		return fmt.Errorf("store heal cursor of %s to %s: %w", bucketName, targetID, err)
	}
	return nil
}

func forgetHealCursor(bucketName, targetID string) error {
	if _, err := bucket.GetBucket(bucketName); errors.Is(err, bucket.ErrBucketNotFound) {
		return nil
	}
	if err := saveHealCursor(bucketName, targetID, nil); err != nil {
		return err
	}
	return saveHealCursor(bucketName, deleteCursorID(targetID), nil)
}
