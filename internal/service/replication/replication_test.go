package replication_test

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/storage"
)

func TestVersionsReplicateWithSourceIDsAndMetadata(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all", DeleteMarkers: true})

	first := h.put("doc.txt", "one")
	second := h.put("doc.txt", "two", func(r *object.PutObjectRequest) {
		r.Headers = storage.ObjectHeaders{CacheControl: "max-age=60", ContentLanguage: "fr", UserMetadata: map[string]string{"owner": "ops"}}
		r.Tags = []storage.Tag{{Key: "env", Value: "prod"}}
	})
	marker, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: srcBucket, Key: "doc.txt"})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}

	for _, v := range []string{first.VersionID, second.VersionID, marker.VersionID} {
		h.waitStatus("doc.txt", v, object.ReplicationCompleted)
	}

	if got := readTarget(t, "doc.txt", first.VersionID); got != "one" {
		t.Fatalf("first version body = %q", got)
	}
	replica, err := targetVersion("doc.txt", second.VersionID)
	if err != nil {
		t.Fatalf("second version on target: %v", err)
	}
	source, _ := object.GetVersionMetadata(srcBucket, "doc.txt", second.VersionID)
	if replica.CreatedAt != source.CreatedAt || replica.ReplicationStatus != object.ReplicationReplica {
		t.Fatalf("replica mtime %d status %q, want %d REPLICA", replica.CreatedAt, replica.ReplicationStatus, source.CreatedAt)
	}
	if replica.CacheControl != "max-age=60" || replica.ContentLanguage != "fr" || replica.UserMetadata["owner"] != "ops" || replica.ContentType != "text/plain" {
		t.Fatalf("headers not carried: %+v", replica.ObjectHeaders)
	}
	if len(replica.Tags) != 1 || replica.Tags[0] != (storage.Tag{Key: "env", Value: "prod"}) {
		t.Fatalf("tags = %+v", replica.Tags)
	}

	current, err := object.GetMetadata(dstBucket, "doc.txt")
	if err != nil || !current.IsDeleteMarker || current.VersionID != marker.VersionID {
		t.Fatalf("target current = %+v, %v; want delete marker %s", current, err, marker.VersionID)
	}

	if st := h.status(); st.Completed != 3 || st.Backlog != 0 {
		t.Fatalf("status = %+v, want 3 completed and an empty backlog", st)
	}
}

func TestDeleteOptionsSelectWhatReplicates(t *testing.T) {
	tests := []struct {
		name          string
		rule          bucket.ReplicationRule
		wantMarker    bool
		wantVersionGo bool
	}{
		{name: "defaults", rule: bucket.ReplicationRule{ID: "r"}},
		{name: "delete markers", rule: bucket.ReplicationRule{ID: "r", DeleteMarkers: true}, wantMarker: true},
		{name: "version deletes", rule: bucket.ReplicationRule{ID: "r", VersionDeletes: true}, wantVersionGo: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.configure(tt.rule)

			kept := h.put("kept", "x")
			gone := h.put("gone", "y")
			h.waitStatus("kept", kept.VersionID, object.ReplicationCompleted)
			h.waitStatus("gone", gone.VersionID, object.ReplicationCompleted)

			marker, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: srcBucket, Key: "kept"})
			if err != nil {
				t.Fatalf("delete marker: %v", err)
			}
			if _, err := object.DeleteObject(&object.DeleteObjectRequest{Bucket: srcBucket, Key: "gone", VersionID: gone.VersionID}); err != nil {
				t.Fatalf("delete version: %v", err)
			}
			h.drain()

			_, markerErr := targetVersion("kept", marker.VersionID)
			if got := markerErr == nil; got != tt.wantMarker {
				t.Fatalf("delete marker on target = %v, want %v", got, tt.wantMarker)
			}
			_, versionErr := targetVersion("gone", gone.VersionID)
			if got := isNotFound(versionErr); got != tt.wantVersionGo {
				t.Fatalf("version removed on target = %v (err %v), want %v", got, versionErr, tt.wantVersionGo)
			}
		})
	}
}

func TestLargeVersionGoesMultipart(t *testing.T) {
	defer replication.SetMultipartLimitsForTest(6<<20, 5<<20)()
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})

	body := make([]byte, 11<<20)
	if _, err := rand.Read(body); err != nil {
		t.Fatalf("rand: %v", err)
	}
	res := h.putBytes("big.bin", body)
	h.waitStatus("big.bin", res.VersionID, object.ReplicationCompleted)

	replica, err := targetVersion("big.bin", res.VersionID)
	if err != nil {
		t.Fatalf("target version: %v", err)
	}
	if len(replica.PartSizes) != 3 || replica.Size != int64(len(body)) {
		t.Fatalf("target parts %v size %d, want 3 parts of %d bytes", replica.PartSizes, replica.Size, len(body))
	}
	if got := readTarget(t, "big.bin", res.VersionID); !bytes.Equal([]byte(got), body) {
		t.Fatal("target body differs from the source")
	}
	if h.proxy.putsOf("big.bin") != 3 {
		t.Fatalf("part uploads = %d, want 3", h.proxy.putsOf("big.bin"))
	}
}

func customerKey(t *testing.T) *object.SSERequest {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("rand: %v", err)
	}
	sum := md5.Sum(key)
	return &object.SSERequest{Algorithm: object.SSEAlgoC, CustomerKey: key, CustomerKeyMD5: base64.StdEncoding.EncodeToString(sum[:])}
}

func TestEncryptedSources(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})

	sealed := h.put("sse-s3", "secret body", func(r *object.PutObjectRequest) { r.SSE = &object.SSERequest{Algorithm: object.SSEAlgoS3} })
	customer := h.put("sse-c", "customer body", func(r *object.PutObjectRequest) { r.SSE = customerKey(t) })
	after := h.put("after", "plain")

	h.waitStatus("sse-s3", sealed.VersionID, object.ReplicationCompleted)
	h.waitStatus("sse-c", customer.VersionID, object.ReplicationFailed)
	h.waitStatus("after", after.VersionID, object.ReplicationCompleted)

	replica, err := targetVersion("sse-s3", sealed.VersionID)
	if err != nil || replica.SSEAlgorithm != object.SSEAlgoS3 {
		t.Fatalf("sse-s3 replica = %+v, %v; want AES256 at rest", replica, err)
	}
	if got := readTarget(t, "sse-s3", sealed.VersionID); got != "secret body" {
		t.Fatalf("sse-s3 replica body = %q", got)
	}
	if _, err := targetVersion("sse-c", customer.VersionID); !isNotFound(err) {
		t.Fatalf("sse-c version reached the target: %v", err)
	}

	st := h.status()
	if st.SkippedSSEC != 1 || st.LastError == "" {
		t.Fatalf("status = %+v, want one skipped SSE-C version with a reason", st)
	}
}

func TestPrefixAndTagFilters(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "logs", Prefix: "logs/", Tags: []storage.Tag{{Key: "keep", Value: "yes"}}})

	tagged := func(r *object.PutObjectRequest) { r.Tags = []storage.Tag{{Key: "keep", Value: "yes"}} }
	match := h.put("logs/a", "a", tagged)
	untagged := h.put("logs/b", "b")
	other := h.put("img/c", "c", tagged)
	h.waitStatus("logs/a", match.VersionID, object.ReplicationCompleted)
	h.drain()

	for _, v := range []struct{ key, id string }{{"logs/b", untagged.VersionID}, {"img/c", other.VersionID}} {
		if got := sourceStatus(srcBucket, v.key, v.id); got != "" {
			t.Fatalf("%s status = %q, want none", v.key, got)
		}
		if _, err := targetVersion(v.key, v.id); !isNotFound(err) {
			t.Fatalf("%s reached the target: %v", v.key, err)
		}
	}
}

func TestReplicaWritesAreNotReplicatedAgain(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})

	replica := h.put("incoming", "from elsewhere", func(r *object.PutObjectRequest) {
		r.Replica = &object.ReplicaSource{VersionID: "remote-1", ModTime: 1000}
	})
	h.drain()

	if got := sourceStatus(srcBucket, "incoming", replica.VersionID); got != object.ReplicationReplica {
		t.Fatalf("incoming status = %q, want REPLICA", got)
	}
	if h.proxy.putsOf("incoming") != 0 {
		t.Fatal("a replica was sent back out")
	}
}

func TestBucketsWithoutReplicationStayOffTheOutbox(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "plain"}); err != nil {
		t.Fatalf("create plain: %v", err)
	}
	res, err := object.PutObject(&object.PutObjectRequest{Bucket: "plain", Key: "k", Body: bytes.NewReader([]byte("x")), ContentType: "text/plain"})
	if err != nil {
		t.Fatalf("put plain: %v", err)
	}

	m, err := object.GetMetadata("plain", "k")
	if err != nil || m.ReplicationStatus != "" {
		t.Fatalf("plain object = %+v, %v; want no replication status", m, err)
	}
	if st := h.status(); st.Backlog != 0 {
		t.Fatalf("backlog = %d after a write to a bucket without replication (version %s)", st.Backlog, res.VersionID)
	}
}

func TestUnconfigureStopsSendsAndClearsEvents(t *testing.T) {
	h := newHarness(t)
	h.configure(bucket.ReplicationRule{ID: "all"})

	first := h.put("k", "x")
	h.waitStatus("k", first.VersionID, object.ReplicationCompleted)

	if err := replication.Unconfigure(srcBucket); err != nil {
		t.Fatalf("Unconfigure: %v", err)
	}

	info, err := bucket.GetBucket(srcBucket)
	if err != nil || info.EmitEvents || info.HasReplication {
		t.Fatalf("bucket = %+v, %v; want event and replication flags cleared", info, err)
	}
	statuses, err := replication.Status(srcBucket)
	if err != nil || len(statuses) != 0 {
		t.Fatalf("statuses = %+v, %v; want none", statuses, err)
	}

	later := h.put("k", "y")
	if got := sourceStatus(srcBucket, "k", later.VersionID); got != "" {
		t.Fatalf("status after unconfigure = %q, want none", got)
	}
	if h.proxy.putsOf("k") != 1 {
		t.Fatalf("puts after unconfigure = %d, want the first one only", h.proxy.putsOf("k"))
	}
	if _, err := bucket.UpdateVersioning(srcBucket, false); err != nil {
		t.Fatalf("suspend versioning once replication is gone: %v", err)
	}
}
