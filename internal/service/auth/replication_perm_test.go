package auth

import (
	"errors"
	"testing"

	"github.com/sowahq/hangar/internal/testutil"
)

func TestReplicationPermissionIsForS3KeysOnly(t *testing.T) {
	testutil.SetupDB(t)

	if _, err := CreateS3Key([]string{PermWrite, PermReplication}, nil); err != nil {
		t.Fatalf("S3 key with replication: %v", err)
	}
	if _, _, err := CreateToken("photos", []string{PermReplication}); !errors.Is(err, ErrInvalidPermission) {
		t.Fatalf("token with replication err=%v want %v", err, ErrInvalidPermission)
	}
}
