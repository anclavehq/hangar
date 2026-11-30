package auth

import (
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

func TestS3KeyAcceptsReplicationPermission(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateS3Key([]string{PermWrite, PermReplication}, nil); err != nil {
		t.Fatalf("S3 key with replication: %v", err)
	}
}
