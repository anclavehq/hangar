package object

import (
	"testing"

	bucketSvc "github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/testutil"
)

func TestRuleChangeDuringAVersionDeleteLeavesNoPendingDelete(t *testing.T) {
	const name = "repl"
	testutil.SetupServer(t)

	if _, err := bucketSvc.CreateBucket(&bucketSvc.CreateBucketRequest{Name: name}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if _, err := bucketSvc.UpdateVersioning(name, true); err != nil {
		t.Fatalf("UpdateVersioning: %v", err)
	}
	target := bucketSvc.RemoteTarget{ID: "t1", Endpoint: "http://127.0.0.1:1", TargetBucket: "dst"}
	if err := bucketSvc.AddRemoteTarget(name, target); err != nil {
		t.Fatalf("AddRemoteTarget: %v", err)
	}

	rule := bucketSvc.ReplicationRule{ID: "all", Enabled: true, VersionDeletes: true, TargetARN: target.ARN()}
	if err := bucketSvc.PutReplication(name, bucketSvc.ReplicationConfiguration{Rules: []bucketSvc.ReplicationRule{rule}}); err != nil {
		t.Fatalf("PutReplication: %v", err)
	}
	version := putSmall(t, name, "k").VersionID

	held, release := make(chan struct{}), make(chan struct{})
	afterPendingDeletesRead = func() {
		close(held)
		<-release
	}
	t.Cleanup(func() { afterPendingDeletesRead = nil })

	deleted := make(chan error, 1)
	go func() {
		_, err := DeleteObject(&DeleteObjectRequest{Bucket: name, Key: "k", VersionID: version})
		deleted <- err
	}()
	<-held

	rule.VersionDeletes = false
	if err := bucketSvc.PutReplication(name, bucketSvc.ReplicationConfiguration{Rules: []bucketSvc.ReplicationRule{rule}}); err != nil {
		t.Fatalf("PutReplication without version deletes: %v", err)
	}

	waiting := make(chan struct{})
	awaitSweptCommits = func() {
		close(waiting)
		AwaitInflightCommits()
	}
	t.Cleanup(func() { awaitSweptCommits = AwaitInflightCommits })

	swept := make(chan error, 1)
	go func() { swept <- SweepPendingVersionDeletes(name) }()

	var sweepErr error
	select {
	case <-waiting:
	case sweepErr = <-swept:
		swept <- sweepErr
	}

	close(release)
	if err := <-deleted; err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	if err := <-swept; err != nil {
		t.Fatalf("SweepPendingVersionDeletes: %v", err)
	}

	if n, err := bucketSvc.CountPendingVersionDeletes(name, target.ID); err != nil || n != 0 {
		t.Fatalf("pending deletes left for a target without version deletes = %d (%v), want 0", n, err)
	}
}
