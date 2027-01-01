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

func TestReplicaCannotReplaceLockedVersion(t *testing.T) {
	tests := []struct {
		name   string
		method string
		lock   func(t *testing.T, s *s3TestServer)
	}{
		{name: "put over compliance", method: http.MethodPut, lock: func(t *testing.T, s *s3TestServer) { putLocked(t, s, "/lck/k", "COMPLIANCE", 24) }},
		{name: "delete over compliance", method: http.MethodDelete, lock: func(t *testing.T, s *s3TestServer) { putLocked(t, s, "/lck/k", "COMPLIANCE", 24) }},
		{name: "put over governance", method: http.MethodPut, lock: func(t *testing.T, s *s3TestServer) { putLocked(t, s, "/lck/k", "GOVERNANCE", 24) }},
		{name: "put over legal hold", method: http.MethodPut, lock: func(t *testing.T, s *s3TestServer) {
			s.doWithHeaders(t, http.MethodPut, "/lck/k", "", []byte("locked-body"), map[string]string{hdrObjectLockLegalHold: "ON"})
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			seedLockedBucket(t, "lck")
			tt.lock(t, s)
			locked, err := object.GetMetadata("lck", "k")
			if err != nil {
				t.Fatalf("locked version: %v", err)
			}

			var body []byte
			if tt.method == http.MethodPut {
				body = []byte("junk")
			}
			resp, _ := s.doWithHeaders(t, tt.method, "/lck/k", "", body, replicaHeaders(locked.VersionID, "1"))
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("status=%d, want 403", resp.StatusCode)
			}

			kept, err := object.GetVersionMetadata("lck", "k", locked.VersionID)
			if err != nil {
				t.Fatalf("locked version is gone: %v", err)
			}
			if kept.ETag != locked.ETag || kept.IsDeleteMarker || kept.ObjectLockMode != locked.ObjectLockMode || kept.ObjectLockLegalHold != locked.ObjectLockLegalHold {
				t.Fatalf("locked version changed: %+v", kept)
			}
		})
	}
}

func TestReplicaSentAgainLeavesLockedVersion(t *testing.T) {
	s := newS3TestServer(t)
	seedLockedBucket(t, "lck")
	if err := bucket.PutObjectLockConfig("lck", &bucket.ObjectLockConfig{Enabled: true, DefaultRetention: &bucket.DefaultRetention{Mode: bucket.ObjectLockModeCompliance, Days: 1}}); err != nil {
		t.Fatalf("default retention: %v", err)
	}

	var first int64
	for attempt := range 2 {
		resp, _ := s.doWithHeaders(t, http.MethodPut, "/lck/k", "", []byte("replica"), replicaHeaders("v-1", "1000"))
		if resp.StatusCode != http.StatusOK || resp.Header.Get("x-amz-version-id") != "v-1" {
			t.Fatalf("attempt %d: status=%d version=%q", attempt, resp.StatusCode, resp.Header.Get("x-amz-version-id"))
		}
		stored, err := object.GetVersionMetadata("lck", "k", "v-1")
		if err != nil || stored.ObjectLockMode != bucket.ObjectLockModeCompliance {
			t.Fatalf("attempt %d: stored %+v, %v", attempt, stored, err)
		}
		if attempt == 0 {
			first = stored.ObjectLockRetainUntilMilli
		}
		if stored.ObjectLockRetainUntilMilli != first {
			t.Fatalf("retention moved from %d to %d", first, stored.ObjectLockRetainUntilMilli)
		}
	}
}

func TestReplicaMultipartSentAgainDropsItsUpload(t *testing.T) {
	s := newS3TestServer(t)
	seedLockedBucket(t, "lck")
	if err := bucket.PutObjectLockConfig("lck", &bucket.ObjectLockConfig{Enabled: true, DefaultRetention: &bucket.DefaultRetention{Mode: bucket.ObjectLockModeCompliance, Days: 1}}); err != nil {
		t.Fatalf("default retention: %v", err)
	}

	for attempt := range 2 {
		uploadID := s.initiateUpload(t, "/lck/big")
		etag := s.uploadPart(t, "/lck/big", uploadID, 1, []byte("replica part"))
		complete := []byte(`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>` + etag + `</ETag></Part></CompleteMultipartUpload>`)
		resp, body := s.doWithHeaders(t, http.MethodPost, "/lck/big", "uploadId="+uploadID, complete, replicaHeaders("v-1", "1000"))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("attempt %d: status=%d body=%s", attempt, resp.StatusCode, body)
		}
		if status, _ := statusOf(t, s.do(t, http.MethodGet, "/lck/big", "uploadId="+uploadID, nil)); status != http.StatusNotFound {
			t.Fatalf("attempt %d: upload still listed, status=%d", attempt, status)
		}
	}
}

func TestReplicaWriteRefusedOutsideKeyScope(t *testing.T) {
	s := newVersionedReplicaTarget(t)
	key, err := auth.CreateS3Key([]string{auth.PermWrite, auth.PermReplication}, []string{"elsewhere"})
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	document := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"` + key.AccessKeyID + `"},"Action":"s3:PutObject","Resource":"arn:aws:s3:::dst/*"}]}`
	if status, body := statusOf(t, s.putPolicy(t, "dst", document)); status != http.StatusNoContent {
		t.Fatalf("policy: %d %s", status, body)
	}

	s.key = key
	resp, body := s.doWithHeaders(t, http.MethodPut, "/dst/k", "", []byte("x"), replicaHeaders("v-9", "1000"))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("replica: status=%d body=%s, want 403", resp.StatusCode, body)
	}
	if plain, body := s.doWithHeaders(t, http.MethodPut, "/dst/k", "", []byte("x"), nil); plain.StatusCode != http.StatusOK {
		t.Fatalf("plain upload: status=%d body=%s", plain.StatusCode, body)
	}
}
