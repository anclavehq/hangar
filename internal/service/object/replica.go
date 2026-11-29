package object

import "github.com/sowahq/hangar/internal/storage"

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
