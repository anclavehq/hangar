package replication

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
)

func (st *stream) replicateVersionDelete(ctx context.Context, cfg bucket.ReplicationConfiguration, key, versionID string) error {
	wanted, err := st.versionDeleteWanted(cfg, key, versionID)
	if err != nil {
		return err
	}
	if !wanted {
		return events.ErrSkip
	}
	return st.sendVersionDelete(ctx, key, versionID, func(cause error) error {
		if isPermanent(cause) {
			return st.countDeleteFailure(key, versionID)
		}
		return nil
	})
}

// healSendVersionDelete resends a deletion from the heal pass. Like healSend, the attempt counts
// toward its retry delay only when the target answers.
func (st *stream) healSendVersionDelete(ctx context.Context, key, versionID string) error {
	targetDown := false
	err := st.sendVersionDelete(ctx, key, versionID, func(cause error) error {
		if isPermanent(cause) || st.targetAnswers(ctx) {
			return st.countDeleteFailure(key, versionID)
		}
		targetDown = true
		return nil
	})

	if targetDown && ctx.Err() == nil {
		return fmt.Errorf("%w: %w", errTargetDown, err)
	}
	return err
}

func (st *stream) countDeleteFailure(key, versionID string) error {
	return bucket.RecordPendingVersionDeleteFailure(st.bucket, st.target.ID, key, versionID, st.svc.healRetryAt)
}

// versionDeleteWanted re-checks a deletion against the source at send time and forgets it when the
// version exists again or no rule replicates its deletion any more: the target must never lose a
// version the source still holds.
func (st *stream) versionDeleteWanted(cfg bucket.ReplicationConfiguration, key, versionID string) (bool, error) {
	_, err := object.GetVersionMetadata(st.bucket, key, versionID)
	if err == nil {
		return false, st.clearVersionDelete(key, versionID)
	}
	if !errors.Is(err, storage.ErrVersionNotFound) && !errors.Is(err, storage.ErrMetadataNotFound) {
		return false, fmt.Errorf("load %s/%s@%s: %w", st.bucket, key, versionID, err)
	}

	if _, ok := cfg.VersionDeleteRule(st.target.ARN(), key); !ok {
		return false, st.clearVersionDelete(key, versionID)
	}
	return true, nil
}

func (st *stream) sendVersionDelete(ctx context.Context, key, versionID string, record failureRecorder) error {
	_, err := st.conn().deleteObject(ctx, key, versionID, nil)
	if status := remoteStatus(err); err != nil && status != http.StatusNotFound && status != http.StatusBadRequest {
		return st.versionDeleteFailed(ctx, key, versionID, err, record)
	}

	if err := st.clearVersionDelete(key, versionID); err != nil {
		return err
	}
	st.counters.completed.Add(1)
	st.retries.succeeded(time.Now())
	return nil
}

// versionDeleteFailed mirrors sendFailed: transient failures go back to the consumer backoff, the
// others leave the deletion pending for the heal pass.
func (st *stream) versionDeleteFailed(ctx context.Context, key, versionID string, cause error, record failureRecorder) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	st.counters.failed.Add(1)
	st.recordError(fmt.Errorf("delete %s@%s: %w", key, versionID, cause))
	if err := record(cause); err != nil {
		return errors.Join(cause, err)
	}

	if isPermanent(cause) {
		return events.ErrSkip
	}
	return &recordedFailure{cause: cause}
}

func (st *stream) clearVersionDelete(key, versionID string) error {
	return bucket.ClearPendingVersionDelete(st.bucket, st.target.ID, key, versionID)
}

func (st *stream) versionDeleteDue(pending bucket.PendingVersionDelete, now time.Time) bool {
	if pending.Attempts > 0 {
		return now.UnixMilli() >= pending.RetryAt
	}
	return now.UnixMilli()-pending.CreatedAt >= st.svc.cfg.HealGrace.Milliseconds()
}

func deleteCursorID(targetID string) string {
	return targetID + "/deletes"
}

// healVersionDeletes resends the deletions of this target still waiting for an acknowledgement
// once they are past their grace period or retry time, with the same budget and resumable cursor
// as the version scan.
func (st *stream) healVersionDeletes(ctx context.Context, cfg bucket.ReplicationConfiguration, now time.Time, budget *healBudget) error {
	cursorID := deleteCursorID(st.target.ID)
	cursor, err := loadHealCursor(st.bucket, cursorID)
	if err != nil {
		return err
	}

	for budget.left() && ctx.Err() == nil {
		var due []bucket.PendingVersionDelete
		next, err := bucket.ScanPendingVersionDeletes(st.bucket, st.target.ID, cursor, healBatchVersions, func(pending bucket.PendingVersionDelete) {
			budget.scanned++
			if st.versionDeleteDue(pending, now) {
				due = append(due, pending)
			}
		})
		if err != nil {
			return err
		}

		for _, pending := range due {
			sent, err := st.healVersionDelete(ctx, cfg, pending, now)
			if err != nil {
				return err
			}
			if sent {
				budget.resent++
			}
		}

		cursor = next
		if err := saveHealCursor(st.bucket, cursorID, cursor); err != nil {
			return err
		}
		if next == nil {
			break
		}
	}
	return nil
}

func (st *stream) healVersionDelete(ctx context.Context, cfg bucket.ReplicationConfiguration, scanned bucket.PendingVersionDelete, now time.Time) (bool, error) {
	if !st.waitWhileSaturated(ctx) {
		return false, ctx.Err()
	}
	if err := st.awaitConnect(ctx); err != nil {
		return false, err
	}

	pending, ok, err := bucket.GetPendingVersionDelete(st.bucket, st.target.ID, scanned.Key, scanned.VersionID)
	if err != nil || !ok || !st.versionDeleteDue(pending, now) {
		return false, err
	}

	wanted, err := st.versionDeleteWanted(cfg, pending.Key, pending.VersionID)
	if err != nil || !wanted {
		return false, err
	}

	err = st.healSendVersionDelete(ctx, pending.Key, pending.VersionID)
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.Is(err, errTargetDown):
		return false, err
	}
	return true, nil
}
