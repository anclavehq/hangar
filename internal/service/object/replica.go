package object

import (
	"errors"
	"fmt"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	ReplicationPending   = "PENDING"
	ReplicationCompleted = "COMPLETED"
	ReplicationFailed    = "FAILED"
	ReplicationReplica   = "REPLICA"
)

type ReplicaSource struct {
	VersionID string
	ModTime   int64
}

func (r *ReplicaSource) stamp(m *storage.Metadatas) {
	m.VersionID = r.VersionID
	m.CreatedAt = r.ModTime
	m.ReplicationStatus = ReplicationReplica
	m.ReplicationStates = nil
}

func replicaTarget(bucketName string, replica, current *storage.Metadatas) (*storage.Metadatas, error) {
	existing, err := lookupVersion(bucketName, replica.Key, replica.VersionID, current)
	if errors.Is(err, storage.ErrVersionNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load version %s of %s/%s: %w", replica.VersionID, bucketName, replica.Key, err)
	}
	return existing, nil
}

func sameReplica(existing, replica *storage.Metadatas) bool {
	return !existing.IsDeleteMarker && existing.Size == replica.Size && existing.ETag == replica.ETag
}

// discardResentReplica accepts a replica sent again after its first answer was lost. The locked
// version stays as it is: refusing it would leave the source marked FAILED until the lock ends.
func (w objectWrite) discardResentReplica() error {
	if w.completedUpload == nil {
		return nil
	}
	if _, err := storage.DeleteMultipart(w.bucket, w.completedUpload.Key, w.completedUpload.UploadID); err != nil {
		return fmt.Errorf("drop upload %s of the replica already stored: %w", w.completedUpload.UploadID, err)
	}
	return nil
}

// placeReplica keeps the current pointer when the incoming replica is older than it:
// versions can reach a target out of order, and an older one must not become current.
func placeReplica(commit *storage.ObjectCommit, current, version *storage.Metadatas) {
	if current == nil || current.VersionID == version.VersionID || isNewerVersion(version, current) {
		return
	}

	commit.Current = current
	commit.ArchiveVersions = []*storage.Metadatas{version}
}

func isNewerVersion(a, b *storage.Metadatas) bool {
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt > b.CreatedAt
	}
	return a.VersionID > b.VersionID
}

func markReplicationPending(info *bucket.BucketInfo, bucketName string, m *storage.Metadatas) error {
	m.ReplicationStatus = ""
	m.ReplicationStates = nil
	if info == nil || !info.HasReplication {
		return nil
	}

	cfg, err := bucket.GetReplication(bucketName)
	if errors.Is(err, bucket.ErrReplicationNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("replication rules for %s/%s: %w", bucketName, m.Key, err)
	}

	for _, target := range cfg.Targets() {
		if _, ok := cfg.RuleForVersion(target, m); ok {
			m.ReplicationStates = append(m.ReplicationStates, storage.ReplicationState{Target: target, Status: ReplicationPending})
		}
	}
	if len(m.ReplicationStates) > 0 {
		m.ReplicationStatus = ReplicationPending
	}
	return nil
}

// pendingVersionDeletes records, in the batch that deletes the version, its deletion for every
// target whose rules replicate version deletes, so a deletion lost before the target acknowledged
// it is sent again by the heal pass.
func pendingVersionDeletes(info *bucket.BucketInfo, bucketName string, version *storage.Metadatas) (*bucket.VersionDeleteRecords, error) {
	if info == nil || !info.HasReplication {
		return nil, nil
	}

	cfg, err := bucket.GetReplication(bucketName)
	if errors.Is(err, bucket.ErrReplicationNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("replication rules for %s/%s: %w", bucketName, version.Key, err)
	}

	var targetIDs []string
	for _, arn := range cfg.Targets() {
		if _, ok := cfg.VersionDeleteRule(arn, version.Key); !ok {
			continue
		}

		target, err := bucket.RemoteTargetByARN(bucketName, arn)
		if err != nil {
			return nil, fmt.Errorf("pending delete of %s/%s@%s: %w", bucketName, version.Key, version.VersionID, err)
		}
		targetIDs = append(targetIDs, target.ID)
	}
	return bucket.NewVersionDeleteRecords(bucketName, version.Key, version.VersionID, targetIDs, time.Now().UnixMilli())
}

// clearPendingVersionDeletesOf lets tests make the cleanup after a replica write fail.
var clearPendingVersionDeletesOf = bucket.ClearPendingVersionDeletesOf

// clearReplicaPendingDeletes runs once the replica is committed, so a failure must not fail the
// write: the heal pass checks the source again and drops a deletion whose version exists.
func clearReplicaPendingDeletes(info *bucket.BucketInfo, bucketName string, replica *storage.Metadatas) {
	if info == nil || !info.HasReplication {
		return
	}

	if err := clearPendingVersionDeletesOf(bucketName, replica.Key, replica.VersionID); err != nil {
		log.Warn().Err(err).Str("bucket", bucketName).Str("key", replica.Key).Str("version", replica.VersionID).Msg("replica stored, its pending version deletions are left for the heal pass")
	}
}

// awaitSweptCommits lets tests see a sweep start waiting for the deletions in flight.
var awaitSweptCommits = AwaitInflightCommits

// SweepPendingVersionDeletes runs after a replication change: once the deletions that read the
// previous rules have committed, it drops the pending deletes of every target that no longer
// receives version deletes.
func SweepPendingVersionDeletes(bucketName string) error {
	awaitSweptCommits()

	cfg, err := bucket.GetReplication(bucketName)
	if err != nil && !errors.Is(err, bucket.ErrReplicationNotFound) {
		return err
	}

	var kept []string
	for _, arn := range cfg.Targets() {
		if !cfg.ReplicatesVersionDeletes(arn) {
			continue
		}
		target, err := bucket.RemoteTargetByARN(bucketName, arn)
		if err != nil {
			return fmt.Errorf("sweep pending deletes of %s: %w", bucketName, err)
		}
		kept = append(kept, target.ID)
	}
	return bucket.SweepPendingVersionDeletes(bucketName, kept)
}

func SetReplicationState(bucketName, key, versionID, target, status string) error {
	_, err := mutateMetadata(bucketName, key, versionID, func(m *storage.Metadatas) error {
		applyReplicationState(m, target, status)
		return nil
	})
	if errors.Is(err, storage.ErrMetadataNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
		return ErrObjectNotFound
	}
	if err != nil {
		return fmt.Errorf("record replication status of %s/%s@%s: %w", bucketName, key, versionID, err)
	}
	return nil
}

// MarkReplicationFailed marks the version FAILED for target and keeps the attempt count and retry
// time of the heal pass.
func MarkReplicationFailed(bucketName, key, versionID, target string) error {
	_, err := mutateMetadata(bucketName, key, versionID, func(m *storage.Metadatas) error {
		state := storage.ReplicationState{Target: target}
		for _, st := range m.ReplicationStates {
			if st.Target == target {
				state = st
			}
		}
		state.Status = ReplicationFailed
		setReplicationState(m, state)
		return nil
	})
	if errors.Is(err, storage.ErrMetadataNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
		return ErrObjectNotFound
	}
	if err != nil {
		return fmt.Errorf("record replication failure of %s/%s@%s: %w", bucketName, key, versionID, err)
	}
	return nil
}

// RecordReplicationFailure marks the version FAILED for target, counts the attempt and stores the
// earliest time, from retryAt and the attempt count, at which a heal pass sends it again.
func RecordReplicationFailure(bucketName, key, versionID, target string, retryAt func(attempts int64) time.Time) error {
	_, err := mutateMetadata(bucketName, key, versionID, func(m *storage.Metadatas) error {
		attempts := int64(1)
		for _, st := range m.ReplicationStates {
			if st.Target == target {
				attempts = st.Attempts + 1
			}
		}
		setReplicationState(m, storage.ReplicationState{Target: target, Status: ReplicationFailed, Attempts: attempts, RetryAt: retryAt(attempts).UnixMilli()})
		return nil
	})
	if errors.Is(err, storage.ErrMetadataNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
		return ErrObjectNotFound
	}
	if err != nil {
		return fmt.Errorf("record replication failure of %s/%s@%s: %w", bucketName, key, versionID, err)
	}
	return nil
}

func applyReplicationState(m *storage.Metadatas, target, status string) {
	setReplicationState(m, storage.ReplicationState{Target: target, Status: status})
}

func setReplicationState(m *storage.Metadatas, state storage.ReplicationState) {
	found := false
	for i := range m.ReplicationStates {
		if m.ReplicationStates[i].Target == state.Target {
			m.ReplicationStates[i] = state
			found = true
		}
	}
	if !found {
		m.ReplicationStates = append(m.ReplicationStates, state)
	}

	m.ReplicationStatus = ReplicationCompleted
	for _, st := range m.ReplicationStates {
		switch st.Status {
		case ReplicationFailed:
			m.ReplicationStatus = ReplicationFailed
			return
		case ReplicationPending:
			m.ReplicationStatus = ReplicationPending
		}
	}
}
