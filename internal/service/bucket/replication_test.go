package bucket

import (
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func setupReplicatedBucket(t *testing.T, versioned bool) RemoteTarget {
	t.Helper()
	testutil.SetupDB(t)

	if _, err := CreateBucket(&CreateBucketRequest{Name: "src"}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	if versioned {
		if _, err := UpdateVersioning("src", true); err != nil {
			t.Fatalf("UpdateVersioning: %v", err)
		}
	}

	target := RemoteTarget{ID: "t1", Endpoint: "http://127.0.0.1:1", TargetBucket: "dst"}
	if err := AddRemoteTarget("src", target); err != nil {
		t.Fatalf("AddRemoteTarget: %v", err)
	}
	return target
}

func TestPutReplicationValidatesBucketAndTargets(t *testing.T) {
	tests := []struct {
		name      string
		versioned bool
		target    string
		wantErr   error
	}{
		{name: "unversioned bucket", versioned: false, target: "arn:hangar:replication::t1:dst", wantErr: ErrReplicationNeedsVersioning},
		{name: "unknown target", versioned: true, target: "arn:hangar:replication::nope:dst", wantErr: ErrRemoteTargetNotFound},
		{name: "valid", versioned: true, target: "arn:hangar:replication::t1:dst"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupReplicatedBucket(t, tt.versioned)

			err := PutReplication("src", ReplicationConfiguration{Rules: []ReplicationRule{{ID: "r", Enabled: true, TargetARN: tt.target}}})
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err=%v want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("PutReplication: %v", err)
			}

			info, err := GetBucket("src")
			if err != nil {
				t.Fatalf("GetBucket: %v", err)
			}
			if !info.EmitEvents || !info.HasReplication {
				t.Fatalf("info = %+v, want events and replication flags set", info)
			}
		})
	}
}

func TestReplicationEventFlagFollowsNotificationsAndRules(t *testing.T) {
	target := setupReplicatedBucket(t, true)
	enabled := ReplicationConfiguration{Rules: []ReplicationRule{{ID: "r", Enabled: true, TargetARN: target.ARN()}}}
	disabled := ReplicationConfiguration{Rules: []ReplicationRule{{ID: "r", Enabled: false, TargetARN: target.ARN()}}}
	rules := NotificationConfiguration{Rules: []NotificationRule{{ID: "n", TargetID: "hook", Events: []string{"s3:ObjectCreated:*"}}}}

	steps := []struct {
		name  string
		apply func() error
		want  bool
	}{
		{name: "replication on", apply: func() error { return PutReplication("src", enabled) }, want: true},
		{name: "notifications cleared keep replication", apply: func() error { return PutNotification("src", NotificationConfiguration{}) }, want: true},
		{name: "rules disabled", apply: func() error { return PutReplication("src", disabled) }, want: false},
		{name: "notifications on", apply: func() error { return PutNotification("src", rules) }, want: true},
		{name: "replication deleted keeps notifications", apply: func() error { return DeleteReplication("src") }, want: true},
		{name: "notifications cleared", apply: func() error { return PutNotification("src", NotificationConfiguration{}) }, want: false},
	}

	for _, step := range steps {
		if err := step.apply(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		info, err := GetBucket("src")
		if err != nil {
			t.Fatalf("%s: GetBucket: %v", step.name, err)
		}
		if info.EmitEvents != step.want {
			t.Fatalf("%s: EmitEvents=%v want %v", step.name, info.EmitEvents, step.want)
		}
	}
}

func TestReplicationBlocksVersioningSuspendAndTargetRemoval(t *testing.T) {
	target := setupReplicatedBucket(t, true)
	if err := PutReplication("src", ReplicationConfiguration{Rules: []ReplicationRule{{ID: "r", Enabled: true, TargetARN: target.ARN()}}}); err != nil {
		t.Fatalf("PutReplication: %v", err)
	}

	if _, err := UpdateVersioning("src", false); !errors.Is(err, ErrVersioningReplicated) {
		t.Fatalf("suspend err=%v want %v", err, ErrVersioningReplicated)
	}
	if err := RemoveRemoteTarget("src", target.ID); !errors.Is(err, ErrRemoteTargetInUse) {
		t.Fatalf("remove err=%v want %v", err, ErrRemoteTargetInUse)
	}

	if err := DeleteReplication("src"); err != nil {
		t.Fatalf("DeleteReplication: %v", err)
	}
	if err := RemoveRemoteTarget("src", target.ID); err != nil {
		t.Fatalf("remove after delete: %v", err)
	}
	if _, err := UpdateVersioning("src", false); err != nil {
		t.Fatalf("suspend after delete: %v", err)
	}
}

func TestRuleForPicksHighestPriorityMatchingRule(t *testing.T) {
	cfg := ReplicationConfiguration{Rules: []ReplicationRule{
		{ID: "low", Priority: 1, Enabled: true, TargetARN: "a"},
		{ID: "high", Priority: 5, Enabled: true, Prefix: "logs/", TargetARN: "a"},
		{ID: "tagged", Priority: 9, Enabled: true, Tags: []storage.Tag{{Key: "env", Value: "prod"}}, TargetARN: "a"},
		{ID: "other", Priority: 10, Enabled: true, TargetARN: "b"},
		{ID: "off", Priority: 20, Enabled: false, TargetARN: "a"},
	}}

	tests := []struct {
		name string
		key  string
		tags []storage.Tag
		want string
	}{
		{name: "plain key", key: "img/x", want: "low"},
		{name: "prefix wins on priority", key: "logs/x", want: "high"},
		{name: "tag filter", key: "logs/x", tags: []storage.Tag{{Key: "env", Value: "prod"}}, want: "tagged"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule, ok := cfg.RuleFor("a", func(r ReplicationRule) bool { return r.Matches(tt.key, tt.tags) })
			if !ok || rule.ID != tt.want {
				t.Fatalf("rule=%q ok=%v want %q", rule.ID, ok, tt.want)
			}
		})
	}
}
