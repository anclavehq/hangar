package s3

import (
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
)

func replicaHeaders(versionID, mtime string) map[string]string {
	return map[string]string{
		replication.HeaderReplica:         "true",
		replication.HeaderSourceVersionID: versionID,
		replication.HeaderSourceMtime:     mtime,
	}
}

func newVersionedReplicaTarget(t *testing.T) *s3TestServer {
	t.Helper()
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "dst"}); err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	if _, err := bucket.UpdateVersioning("dst", true); err != nil {
		t.Fatalf("enable versioning: %v", err)
	}
	return s
}

func TestReplicaPutKeepsSourceVersionAndOrder(t *testing.T) {
	s := newVersionedReplicaTarget(t)

	resp, _ := s.doWithHeaders(t, http.MethodPut, "/dst/k", "", []byte("newer"), replicaHeaders("v-2", "2000"))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("x-amz-version-id") != "v-2" {
		t.Fatalf("newer replica: status=%d version=%q", resp.StatusCode, resp.Header.Get("x-amz-version-id"))
	}

	resp, _ = s.doWithHeaders(t, http.MethodPut, "/dst/k", "", []byte("older"), replicaHeaders("v-1", "1000"))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("x-amz-version-id") != "v-1" {
		t.Fatalf("older replica: status=%d version=%q", resp.StatusCode, resp.Header.Get("x-amz-version-id"))
	}

	current, err := object.GetMetadata("dst", "k")
	if err != nil {
		t.Fatalf("current: %v", err)
	}
	if current.VersionID != "v-2" || current.CreatedAt != 2000 || current.ReplicationStatus != object.ReplicationReplica {
		t.Fatalf("current = %s@%d status %q, want v-2@2000 REPLICA", current.VersionID, current.CreatedAt, current.ReplicationStatus)
	}

	older, err := object.GetVersionMetadata("dst", "k", "v-1")
	if err != nil || older.CreatedAt != 1000 {
		t.Fatalf("older version = %+v, %v", older, err)
	}

	head, _ := s.doWithHeaders(t, http.MethodHead, "/dst/k", "versionId=v-1", nil, nil)
	if got := head.Header.Get("x-amz-replication-status"); got != object.ReplicationReplica {
		t.Fatalf("x-amz-replication-status = %q, want REPLICA", got)
	}
}

func TestReplicaHeadersNeedReplicationPermission(t *testing.T) {
	tests := []struct {
		name        string
		perms       []string
		wantReplica bool
	}{
		{name: "write only key", perms: []string{auth.PermWrite}, wantReplica: false},
		{name: "replication key", perms: []string{auth.PermWrite, auth.PermReplication}, wantReplica: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newVersionedReplicaTarget(t)
			key, err := auth.CreateS3Key(tt.perms, nil)
			if err != nil {
				t.Fatalf("create key: %v", err)
			}

			previous := s.key
			s.key = key
			resp, _ := s.doWithHeaders(t, http.MethodPut, "/dst/k", "", []byte("x"), replicaHeaders("v-9", "1000"))
			s.key = previous

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d", resp.StatusCode)
			}
			if got := resp.Header.Get("x-amz-version-id") == "v-9"; got != tt.wantReplica {
				t.Fatalf("source version kept = %v, want %v", got, tt.wantReplica)
			}
		})
	}
}

func TestReplicaDeleteMarkerKeepsSourceVersion(t *testing.T) {
	s := newVersionedReplicaTarget(t)
	s.doWithHeaders(t, http.MethodPut, "/dst/k", "", []byte("x"), replicaHeaders("v-1", "1000"))

	resp, _ := s.doWithHeaders(t, http.MethodDelete, "/dst/k", "", nil, replicaHeaders("dm-1", "3000"))
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("x-amz-version-id") != "dm-1" || resp.Header.Get("x-amz-delete-marker") != "true" {
		t.Fatalf("delete: status=%d version=%q marker=%q", resp.StatusCode, resp.Header.Get("x-amz-version-id"), resp.Header.Get("x-amz-delete-marker"))
	}

	current, err := object.GetMetadata("dst", "k")
	if err != nil || !current.IsDeleteMarker || current.VersionID != "dm-1" || current.CreatedAt != 3000 {
		t.Fatalf("current = %+v, %v", current, err)
	}
}

func TestReplicaHeadersRejectMalformedValues(t *testing.T) {
	s := newVersionedReplicaTarget(t)

	resp, _ := s.doWithHeaders(t, http.MethodPut, "/dst/k", "", []byte("x"), replicaHeaders("v-1", "yesterday"))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", resp.StatusCode)
	}
}
