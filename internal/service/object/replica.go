package object

import (
	"errors"
	"fmt"

	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/storage"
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

func applyReplicationState(m *storage.Metadatas, target, status string) {
	found := false
	for i := range m.ReplicationStates {
		if m.ReplicationStates[i].Target == target {
			m.ReplicationStates[i].Status = status
			found = true
		}
	}
	if !found {
		m.ReplicationStates = append(m.ReplicationStates, storage.ReplicationState{Target: target, Status: status})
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
