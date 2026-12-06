package auth

import (
	"bytes"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestS3KeySecretEncryptedAtRest(t *testing.T) {
	testutil.SetupDB(t)
	config.SetMasterKeyForTest(bytes.Repeat([]byte{5}, 32))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

	k, err := CreateS3Key([]string{PermRead}, nil)
	if err != nil {
		t.Fatalf("CreateS3Key: %v", err)
	}

	raw, err := database.LocalStore().Get(s3KeyKey(k.AccessKeyID))
	if err != nil {
		t.Fatalf("get raw: %v", err)
	}
	if bytes.Contains(raw, []byte(k.SecretKey)) {
		t.Fatal("secret key stored in cleartext")
	}

	got, err := GetS3Key(k.AccessKeyID)
	if err != nil {
		t.Fatalf("GetS3Key: %v", err)
	}
	if got.SecretKey != k.SecretKey {
		t.Fatal("decrypted secret does not match")
	}
}

func TestS3KeyPlaintextWithoutMaster(t *testing.T) {
	testutil.SetupDB(t)
	config.SetMasterKeyForTest(nil)

	k, err := CreateS3Key([]string{PermRead}, nil)
	if err != nil {
		t.Fatalf("CreateS3Key: %v", err)
	}

	got, err := GetS3Key(k.AccessKeyID)
	if err != nil {
		t.Fatalf("GetS3Key: %v", err)
	}
	if got.SecretKey != k.SecretKey {
		t.Fatal("secret mismatch without master")
	}
}

func TestCreateS3Key(t *testing.T) {
	tests := []struct {
		name    string
		perms   []string
		buckets []string
		wantErr bool
	}{
		{name: "single perm all buckets", perms: []string{"read"}, buckets: nil, wantErr: false},
		{name: "multi perms scoped", perms: []string{"read", "write"}, buckets: []string{"b1", "b2"}, wantErr: false},
		{name: "admin", perms: []string{"admin"}, buckets: nil, wantErr: false},
		{name: "no perms", perms: nil, buckets: nil, wantErr: true},
		{name: "invalid perm", perms: []string{"hack"}, buckets: nil, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			k, err := CreateS3Key(tt.perms, tt.buckets)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateS3Key: %v", err)
			}
			if len(k.AccessKeyID) != accessKeyIDLen {
				t.Fatalf("access key id len=%d want=%d", len(k.AccessKeyID), accessKeyIDLen)
			}
			if k.SecretKey == "" {
				t.Fatalf("empty secret")
			}
			got, err := GetS3Key(k.AccessKeyID)
			if err != nil {
				t.Fatalf("GetS3Key: %v", err)
			}
			if got.SecretKey != k.SecretKey {
				t.Fatalf("secret mismatch")
			}
		})
	}
}

func TestS3KeyRevokeAndList(t *testing.T) {
	testutil.SetupDB(t)
	k1, err := CreateS3Key([]string{"read"}, nil)
	if err != nil {
		t.Fatalf("create k1: %v", err)
	}
	k2, err := CreateS3Key([]string{"write"}, []string{"b1"})
	if err != nil {
		t.Fatalf("create k2: %v", err)
	}

	list, err := ListS3Keys()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("want 2 got %d", len(list))
	}

	if err := RevokeS3Key(k1.AccessKeyID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := GetS3Key(k1.AccessKeyID); !errors.Is(err, ErrS3KeyNotFound) {
		t.Fatalf("get revoked err=%v want=ErrS3KeyNotFound", err)
	}
	if err := RevokeS3Key(k1.AccessKeyID); !errors.Is(err, ErrS3KeyNotFound) {
		t.Fatalf("double revoke err=%v want=ErrS3KeyNotFound", err)
	}

	if _, err := GetS3Key(k2.AccessKeyID); err != nil {
		t.Fatalf("k2 should still exist: %v", err)
	}
}

func TestS3KeyAllowsBucket(t *testing.T) {
	tests := []struct {
		name    string
		buckets []string
		revoked bool
		bucket  string
		want    bool
	}{
		{name: "wildcard empty", buckets: nil, bucket: "any", want: true},
		{name: "match", buckets: []string{"a", "b"}, bucket: "b", want: true},
		{name: "miss", buckets: []string{"a", "b"}, bucket: "c", want: false},
		{name: "revoked empty grants nothing", buckets: []string{}, revoked: true, bucket: "any", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := &S3Key{Buckets: tt.buckets, BucketsRevoked: tt.revoked}
			if got := k.AllowsBucket(tt.bucket); got != tt.want {
				t.Fatalf("got=%v want=%v", got, tt.want)
			}
		})
	}
}

func TestS3KeyHasPermission(t *testing.T) {
	tests := []struct {
		name  string
		perms []string
		check string
		want  bool
	}{
		{name: "direct", perms: []string{"read", "write"}, check: "read", want: true},
		{name: "missing", perms: []string{"read"}, check: "delete", want: false},
		{name: "admin implies", perms: []string{"admin"}, check: "delete", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			k := &S3Key{Permissions: tt.perms}
			if got := k.HasPermission(tt.check); got != tt.want {
				t.Fatalf("got=%v want=%v", got, tt.want)
			}
		})
	}
}

func TestUpdateS3Key(t *testing.T) {
	testutil.SetupDB(t)
	k, err := CreateS3Key([]string{"read"}, []string{"b1"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	secret := k.SecretKey

	upd, err := UpdateS3Key(k.AccessKeyID, []string{"read", "write", "delete"}, []string{"b1", "b2"})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !upd.HasPermission("delete") || !upd.HasPermission("write") {
		t.Fatalf("perms not updated: %v", upd.Permissions)
	}
	if upd.SecretKey != secret {
		t.Fatalf("secret changed on update")
	}
	if upd.AccessKeyID != k.AccessKeyID {
		t.Fatalf("access key id changed")
	}

	got, err := GetS3Key(k.AccessKeyID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if !got.HasPermission("delete") || len(got.Buckets) != 2 {
		t.Fatalf("persisted state wrong: perms=%v buckets=%v", got.Permissions, got.Buckets)
	}

	if _, err := UpdateS3Key(k.AccessKeyID, []string{"bogus"}, nil); err == nil {
		t.Fatal("invalid permission accepted")
	}

	if _, err := UpdateS3Key("AKIA-nonexistent", []string{"read"}, nil); !errors.Is(err, ErrS3KeyNotFound) {
		t.Fatalf("update unknown key err=%v want ErrS3KeyNotFound", err)
	}
}

func TestGetS3KeyReflectsLatestStoredState(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, id string)
		check  func(t *testing.T, got *S3Key, err error)
	}{
		{
			name: "revoked key is rejected on the next lookup",
			change: func(t *testing.T, id string) {
				if err := RevokeS3Key(id); err != nil {
					t.Fatalf("RevokeS3Key: %v", err)
				}
			},
			check: func(t *testing.T, _ *S3Key, err error) {
				if !errors.Is(err, ErrS3KeyNotFound) {
					t.Fatalf("err = %v, want ErrS3KeyNotFound", err)
				}
			},
		},
		{
			name: "updated permissions are visible on the next lookup",
			change: func(t *testing.T, id string) {
				if _, err := UpdateS3Key(id, []string{PermWrite}, []string{"b1"}); err != nil {
					t.Fatalf("UpdateS3Key: %v", err)
				}
			},
			check: func(t *testing.T, got *S3Key, err error) {
				if err != nil || !got.HasPermission(PermWrite) || got.HasPermission(PermRead) || !got.AllowsBucket("b1") {
					t.Fatalf("got %+v, %v; want write-only key scoped to b1", got, err)
				}
			},
		},
		{
			name: "mutating a returned key does not leak into later lookups",
			change: func(t *testing.T, id string) {
				got, err := GetS3Key(id)
				if err != nil {
					t.Fatalf("GetS3Key: %v", err)
				}
				got.Permissions[0] = PermAdmin
				got.SecretKey = "tampered"
			},
			check: func(t *testing.T, got *S3Key, err error) {
				if err != nil || got.HasPermission(PermAdmin) || got.SecretKey == "tampered" {
					t.Fatalf("got %+v, %v; want the stored key", got, err)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupDB(t)
			config.SetMasterKeyForTest(nil)

			k, err := CreateS3Key([]string{PermRead}, nil)
			if err != nil {
				t.Fatalf("CreateS3Key: %v", err)
			}
			if _, err := GetS3Key(k.AccessKeyID); err != nil {
				t.Fatalf("warm lookup: %v", err)
			}

			tc.change(t, k.AccessKeyID)

			got, err := GetS3Key(k.AccessKeyID)
			tc.check(t, got, err)
		})
	}
}

func TestGetS3KeyFollowsMasterKeyChange(t *testing.T) {
	testutil.SetupDB(t)
	config.SetMasterKeyForTest(bytes.Repeat([]byte{5}, 32))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

	k, err := CreateS3Key([]string{PermRead}, nil)
	if err != nil {
		t.Fatalf("CreateS3Key: %v", err)
	}
	if _, err := GetS3Key(k.AccessKeyID); err != nil {
		t.Fatalf("warm lookup: %v", err)
	}

	config.SetMasterKeyForTest(nil)

	if _, err := GetS3Key(k.AccessKeyID); !errors.Is(err, ErrS3KeyMasterMissing) {
		t.Fatalf("err = %v, want ErrS3KeyMasterMissing", err)
	}
}

type recordingHook struct {
	deleted []string
}

func (h *recordingHook) Augment(ops []database.BatchOp) ([]database.BatchOp, func(error), error) {
	for _, op := range ops {
		if op.Delete {
			h.deleted = append(h.deleted, string(op.Key))
		}
	}
	return ops, nil, nil
}

func (h *recordingHook) CheckRange(start, end []byte) error { return nil }

func TestRevokeUserS3KeysReachesTheReplicationHook(t *testing.T) {
	testutil.SetupDB(t)

	first, err := CreateUserS3Key("alice")
	if err != nil {
		t.Fatalf("CreateUserS3Key: %v", err)
	}
	second, err := CreateUserS3Key("alice")
	if err != nil {
		t.Fatalf("CreateUserS3Key: %v", err)
	}
	other, err := CreateUserS3Key("bob")
	if err != nil {
		t.Fatalf("CreateUserS3Key: %v", err)
	}

	hook := &recordingHook{}
	database.LocalStore().SetHook(hook)
	t.Cleanup(database.LocalStore().ClearHook)

	if err := RevokeUserS3Keys("alice"); err != nil {
		t.Fatalf("RevokeUserS3Keys: %v", err)
	}

	want := map[string]bool{string(s3KeyKey(first.AccessKeyID)): true, string(s3KeyKey(second.AccessKeyID)): true}
	if len(hook.deleted) != len(want) {
		t.Fatalf("hook saw %d deletions, want %d: %v", len(hook.deleted), len(want), hook.deleted)
	}
	for _, key := range hook.deleted {
		if !want[key] {
			t.Errorf("hook saw an unexpected deletion %q", key)
		}
	}
	if _, err := GetS3Key(other.AccessKeyID); err != nil {
		t.Errorf("the key of another user was removed: %v", err)
	}
}
