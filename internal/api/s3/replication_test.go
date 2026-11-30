package s3

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/replication"
	"github.com/anclavehq/hangar/internal/service/sse"
)

func declareReplicationTarget(t *testing.T, sourceBucket string) replication.TargetView {
	t.Helper()
	config.SetMasterKeyForTest(bytes.Repeat([]byte{7}, 32))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

	app := NewRouter(time.Now)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- app.Listener(ln) }()
	t.Cleanup(func() {
		_ = app.ShutdownWithTimeout(5 * time.Second)
		<-serveErr
	})

	key, err := auth.CreateS3Key([]string{auth.PermAdmin}, nil)
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	target, err := replication.AddTarget(context.Background(), sourceBucket, replication.TargetInput{
		Endpoint:     "http://" + ln.Addr().String(),
		TargetBucket: "dst",
		AccessKeyID:  key.AccessKeyID,
		SecretKey:    key.SecretKey,
	})
	if err != nil {
		t.Fatalf("AddTarget: %v", err)
	}
	return target
}

func replicationBody(arn string) []byte {
	return []byte(`<ReplicationConfiguration><Role></Role>` +
		`<Rule><ID>logs</ID><Priority>2</Priority><Status>Enabled</Status>` +
		`<Filter><And><Prefix>logs/</Prefix><Tag><Key>env</Key><Value>prod</Value></Tag></And></Filter>` +
		`<ExistingObjectReplication><Status>Enabled</Status></ExistingObjectReplication>` +
		`<Destination><Bucket>` + arn + `</Bucket></Destination></Rule>` +
		`<Rule><ID>all</ID><Priority>1</Priority><Status>Enabled</Status><Filter><Prefix></Prefix></Filter>` +
		`<DeleteMarkerReplication><Status>Enabled</Status></DeleteMarkerReplication>` +
		`<DeleteReplication><Status>Enabled</Status></DeleteReplication>` +
		`<SourceSelectionCriteria><SseKmsEncryptedObjects><Status>Enabled</Status></SseKmsEncryptedObjects></SourceSelectionCriteria>` +
		`<Destination><Bucket>` + arn + `</Bucket></Destination></Rule>` +
		`</ReplicationConfiguration>`)
}

func TestBucketReplicationXMLRoundTrip(t *testing.T) {
	s := newVersionedReplicaTarget(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "src"}); err != nil {
		t.Fatalf("create src: %v", err)
	}
	if _, err := bucket.UpdateVersioning("src", true); err != nil {
		t.Fatalf("version src: %v", err)
	}
	target := declareReplicationTarget(t, "src")

	resp, raw := s.doWithHeaders(t, http.MethodPut, "/src", "replication=", replicationBody(target.ARN), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put: %d %s", resp.StatusCode, raw)
	}

	stored, err := bucket.GetReplication("src")
	if err != nil {
		t.Fatalf("GetReplication: %v", err)
	}
	want := []bucket.ReplicationRule{
		{ID: "logs", Priority: 2, Enabled: true, Prefix: "logs/", Tags: stored.Rules[0].Tags, ExistingObjects: true, TargetARN: target.ARN},
		{ID: "all", Priority: 1, Enabled: true, DeleteMarkers: true, VersionDeletes: true, KMSEncrypted: true, TargetARN: target.ARN},
	}
	if len(stored.Rules) != 2 || len(stored.Rules[0].Tags) != 1 || stored.Rules[0].Tags[0].Key != "env" {
		t.Fatalf("stored rules = %+v", stored.Rules)
	}
	for i := range want {
		got := stored.Rules[i]
		got.Tags = want[i].Tags
		if got.ID != want[i].ID || got.Priority != want[i].Priority || got.Prefix != want[i].Prefix || got.DeleteMarkers != want[i].DeleteMarkers ||
			got.VersionDeletes != want[i].VersionDeletes || got.ExistingObjects != want[i].ExistingObjects || got.KMSEncrypted != want[i].KMSEncrypted || got.TargetARN != want[i].TargetARN {
			t.Fatalf("rule %d = %+v, want %+v", i, got, want[i])
		}
	}

	resp, raw = s.doWithHeaders(t, http.MethodGet, "/src", "replication=", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get: %d %s", resp.StatusCode, raw)
	}
	var out ReplicationConfigurationXML
	if err := xml.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Rules) != 2 || out.Rules[0].Destination.Bucket != target.ARN || out.Rules[0].Filter.And == nil || out.Rules[1].DeleteMarkerReplication.Status != "Enabled" {
		t.Fatalf("get = %s", raw)
	}
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("configuration exposes a secret: %s", raw)
	}

	resp, _ = s.doWithHeaders(t, http.MethodDelete, "/src", "replication=", nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	resp, _ = s.doWithHeaders(t, http.MethodGet, "/src", "replication=", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get after delete: %d", resp.StatusCode)
	}
}

func TestPutBucketReplicationRefusals(t *testing.T) {
	tests := []struct {
		name      string
		versioned bool
		arn       func(replication.TargetView) string
		wantCode  string
	}{
		{name: "unversioned source", versioned: false, arn: func(v replication.TargetView) string { return v.ARN }, wantCode: "InvalidRequest"},
		{name: "unknown destination", versioned: true, arn: func(replication.TargetView) string { return "arn:hangar:replication::nope:dst" }, wantCode: "InvalidArgument"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newVersionedReplicaTarget(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "src"}); err != nil {
				t.Fatalf("create src: %v", err)
			}
			if tt.versioned {
				if _, err := bucket.UpdateVersioning("src", true); err != nil {
					t.Fatalf("version src: %v", err)
				}
			}
			target := declareReplicationTarget(t, "src")

			resp, raw := s.doWithHeaders(t, http.MethodPut, "/src", "replication=", replicationBody(tt.arn(target)), nil)
			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), tt.wantCode) {
				t.Fatalf("status=%d body=%s, want 400 %s", resp.StatusCode, raw, tt.wantCode)
			}
		})
	}
}

func TestSuspendingVersioningWithReplicationIsRefused(t *testing.T) {
	s := newVersionedReplicaTarget(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "src"}); err != nil {
		t.Fatalf("create src: %v", err)
	}
	if _, err := bucket.UpdateVersioning("src", true); err != nil {
		t.Fatalf("version src: %v", err)
	}
	target := declareReplicationTarget(t, "src")
	if resp, raw := s.doWithHeaders(t, http.MethodPut, "/src", "replication=", replicationBody(target.ARN), nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("put replication: %d %s", resp.StatusCode, raw)
	}

	body := []byte(`<VersioningConfiguration><Status>Suspended</Status></VersioningConfiguration>`)
	resp, raw := s.doWithHeaders(t, http.MethodPut, "/src", "versioning=", body, nil)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(raw), "InvalidBucketState") {
		t.Fatalf("suspend: %d %s", resp.StatusCode, raw)
	}
}

func TestBucketReplicationManagementRequiresAdmin(t *testing.T) {
	selfGrant := `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"WRITER"},"Action":["s3:PutReplicationConfiguration","s3:GetReplicationConfiguration"],"Resource":"arn:aws:s3:::src"}}`

	callers := []struct {
		name    string
		perms   []string
		buckets []string
		granted bool
	}{
		{name: "write key", perms: []string{auth.PermRead, auth.PermWrite}},
		{name: "write key granted by the policy", perms: []string{auth.PermRead, auth.PermWrite}, granted: true},
		{name: "admin key scoped to another bucket", perms: []string{auth.PermAdmin}, buckets: []string{"dst"}},
	}

	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			s := newVersionedReplicaTarget(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "src"}); err != nil {
				t.Fatalf("create src: %v", err)
			}
			if _, err := bucket.UpdateVersioning("src", true); err != nil {
				t.Fatalf("version src: %v", err)
			}
			target := declareReplicationTarget(t, "src")

			key, err := auth.CreateS3Key(caller.perms, caller.buckets)
			if err != nil {
				t.Fatalf("create key: %v", err)
			}
			if caller.granted {
				grant := strings.ReplaceAll(selfGrant, "WRITER", key.AccessKeyID)
				if status, resp := statusOf(t, s.putPolicy(t, "src", grant)); status != http.StatusNoContent {
					t.Fatalf("put grant status=%d body=%s", status, resp)
				}
			}

			if status, resp := statusOf(t, s.as(t, key, http.MethodPut, "/src", "replication=", replicationBody(target.ARN))); status != http.StatusForbidden {
				t.Fatalf("put status=%d want 403 body=%s", status, resp)
			}
			if _, err := bucket.GetReplication("src"); !errors.Is(err, bucket.ErrReplicationNotFound) {
				t.Fatalf("configuration stored by a non-admin key: %v", err)
			}

			if status, resp := statusOf(t, s.do(t, http.MethodPut, "/src", "replication=", replicationBody(target.ARN))); status != http.StatusOK {
				t.Fatalf("admin put status=%d body=%s", status, resp)
			}
			if status, resp := statusOf(t, s.as(t, key, http.MethodDelete, "/src", "replication=", nil)); status != http.StatusForbidden {
				t.Fatalf("delete status=%d want 403 body=%s", status, resp)
			}
			if status, resp := statusOf(t, s.do(t, http.MethodDelete, "/src", "replication=", nil)); status != http.StatusNoContent {
				t.Fatalf("admin delete status=%d body=%s", status, resp)
			}
		})
	}
}

func TestPutBucketReplicationWithUnreachableKMSReturns503(t *testing.T) {
	s := newVersionedReplicaTarget(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "src"}); err != nil {
		t.Fatalf("create src: %v", err)
	}
	if _, err := bucket.UpdateVersioning("src", true); err != nil {
		t.Fatalf("version src: %v", err)
	}
	target := declareReplicationTarget(t, "src")

	sse.Install(unreachableKMS{})
	t.Cleanup(func() { sse.Install(nil) })

	resp, raw := s.doWithHeaders(t, http.MethodPut, "/src", "replication=", replicationBody(target.ARN), nil)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(raw), "<Code>ServiceUnavailable</Code>") {
		t.Fatalf("status=%d body=%s want 503 ServiceUnavailable", resp.StatusCode, raw)
	}
	if strings.Contains(string(raw), "vault") {
		t.Fatalf("error body exposes KMS details: %s", raw)
	}
}
