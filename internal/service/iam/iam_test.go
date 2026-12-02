package iam

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/policy"
)

func TestValidateName(t *testing.T) {
	valid := []string{"a", "alice", "Alice.B-2_x", "a+b=c,d@e", strings.Repeat("x", 64)}
	invalid := []string{"", strings.Repeat("x", 65), "a b", "a/b", "a:b", "é", "a*", "../x", "a\nb"}

	for _, name := range valid {
		if err := validateName(name); err != nil {
			t.Errorf("validateName(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range invalid {
		if err := validateName(name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("validateName(%q) = %v, want ErrInvalidName", name, err)
		}
	}
}

func TestUserLifecycle(t *testing.T) {
	setup(t)

	created, err := CreateUser("alice")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if created.Disabled || created.CreatedAt == 0 || created.Policies == nil || created.Groups == nil {
		t.Errorf("created user = %+v", created)
	}

	if _, err := CreateUser("alice"); !errors.Is(err, ErrUserExists) {
		t.Errorf("duplicate: %v, want ErrUserExists", err)
	}
	if _, err := CreateUser("bad name"); !errors.Is(err, ErrInvalidName) {
		t.Errorf("invalid name: %v, want ErrInvalidName", err)
	}

	users, err := ListUsers()
	if err != nil || len(users) != 1 || users[0].Name != "alice" {
		t.Errorf("list = %+v, %v", users, err)
	}

	if _, err := GetUser("bob"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("get unknown: %v, want ErrUserNotFound", err)
	}
	if err := DeleteUser("bob"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("delete unknown: %v, want ErrUserNotFound", err)
	}
}

func TestDeleteUserDeletesItsKeys(t *testing.T) {
	setup(t)
	mustUser(t, "alice")
	mustUser(t, "bob")

	aliceKey, err := CreateUserKey("alice")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	bobKey, err := CreateUserKey("bob")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	legacy, err := auth.CreateS3Key([]string{auth.PermRead}, nil)
	if err != nil {
		t.Fatalf("create legacy key: %v", err)
	}

	if aliceKey.User != "alice" || len(aliceKey.Permissions) != 0 || aliceKey.HasPermission(auth.PermRead) || aliceKey.AllowsBucket("any") {
		t.Errorf("user key = %+v: it must carry no permission of its own", aliceKey)
	}

	if err := DeleteUser("alice"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if _, err := auth.GetS3Key(aliceKey.AccessKeyID); !errors.Is(err, auth.ErrS3KeyNotFound) {
		t.Errorf("key of the deleted user: %v, want ErrS3KeyNotFound", err)
	}
	for _, id := range []string{bobKey.AccessKeyID, legacy.AccessKeyID} {
		if _, err := auth.GetS3Key(id); err != nil {
			t.Errorf("unrelated key %s: %v", id, err)
		}
	}
}

func TestCreateUserKeyNeedsAUser(t *testing.T) {
	setup(t)

	if _, err := CreateUserKey("ghost"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("key for an unknown user: %v, want ErrUserNotFound", err)
	}
}

func TestUserKeyPermissionsCannotBeSet(t *testing.T) {
	setup(t)
	mustUser(t, "alice")

	key, err := CreateUserKey("alice")
	if err != nil {
		t.Fatalf("create key: %v", err)
	}
	if _, err := auth.UpdateS3Key(key.AccessKeyID, []string{auth.PermAdmin}, nil); !errors.Is(err, auth.ErrUserKeyPermissions) {
		t.Errorf("update of a user key: %v, want ErrUserKeyPermissions", err)
	}
}

func TestPolicyValidation(t *testing.T) {
	setup(t)

	tests := []struct {
		name     string
		document string
		want     error
	}{
		{"valid", readAlpha, nil},
		{"star resource", allowAll, nil},
		{"principal is refused", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"arn:aws:s3:::a/*"}]}`, policy.ErrMalformedPolicy},
		{"not principal is refused", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","NotPrincipal":{"AWS":"x"},"Action":"s3:GetObject","Resource":"arn:aws:s3:::a/*"}]}`, policy.ErrMalformedPolicy},
		{"not json", `nope`, policy.ErrMalformedPolicy},
		{"missing resource", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject"}]}`, policy.ErrMalformedPolicy},
		{"non s3 action", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"ec2:Run","Resource":"*"}]}`, policy.ErrMalformedPolicy},
		{"foreign resource", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:ec2:::x"}]}`, policy.ErrMalformedPolicy},
		{"too large", `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"` + strings.Repeat("a", 21<<10) + `"}]}`, policy.ErrPolicyTooLarge},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := CreatePolicy("p"+string(rune('a'+i)), []byte(tt.document))
			if !errors.Is(err, tt.want) && (tt.want != nil || err != nil) {
				t.Errorf("CreatePolicy = %v, want %v", err, tt.want)
			}
		})
	}

	if _, err := CreatePolicy("bad name", []byte(readAlpha)); !errors.Is(err, ErrInvalidName) {
		t.Errorf("invalid name: %v, want ErrInvalidName", err)
	}
	if _, err := CreatePolicy("pa", []byte(readAlpha)); !errors.Is(err, ErrPolicyExists) {
		t.Errorf("duplicate: %v, want ErrPolicyExists", err)
	}
}

func TestDeletePolicyRefusedWhileAttached(t *testing.T) {
	setup(t)
	mustPolicy(t, "read", readAlpha)
	mustUser(t, "alice", "read")
	if _, err := CreateGroup("team"); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := AttachGroupPolicy("team", "read"); err != nil {
		t.Fatalf("attach: %v", err)
	}

	if err := DeletePolicy("read"); !errors.Is(err, ErrPolicyInUse) {
		t.Fatalf("delete while attached to a user: %v, want ErrPolicyInUse", err)
	}

	if _, err := DetachUserPolicy("alice", "read"); err != nil {
		t.Fatalf("detach user: %v", err)
	}
	if err := DeletePolicy("read"); !errors.Is(err, ErrPolicyInUse) {
		t.Fatalf("delete while attached to a group: %v, want ErrPolicyInUse", err)
	}

	if _, err := DetachGroupPolicy("team", "read"); err != nil {
		t.Fatalf("detach group: %v", err)
	}
	if err := DeletePolicy("read"); err != nil {
		t.Fatalf("delete detached: %v", err)
	}
	if _, err := GetPolicy("read"); !errors.Is(err, ErrPolicyNotFound) {
		t.Errorf("get deleted: %v, want ErrPolicyNotFound", err)
	}
}

func TestAttachAndDetachRules(t *testing.T) {
	setup(t)
	mustPolicy(t, "read", readAlpha)
	mustUser(t, "alice")

	if _, err := AttachUserPolicy("alice", "missing"); !errors.Is(err, ErrPolicyNotFound) {
		t.Errorf("attach unknown policy: %v, want ErrPolicyNotFound", err)
	}
	if _, err := AttachUserPolicy("nobody", "read"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("attach to unknown user: %v, want ErrUserNotFound", err)
	}

	if _, err := AttachUserPolicy("alice", "read"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	user, err := AttachUserPolicy("alice", "read")
	if err != nil || !slices.Equal(user.Policies, []string{"read"}) {
		t.Errorf("attach twice = %+v, %v: want one attachment", user, err)
	}

	if _, err := DetachUserPolicy("alice", "read"); err != nil {
		t.Fatalf("detach: %v", err)
	}
	if _, err := DetachUserPolicy("alice", "read"); !errors.Is(err, ErrNotAttached) {
		t.Errorf("detach twice: %v, want ErrNotAttached", err)
	}
}

func TestGroupMembership(t *testing.T) {
	setup(t)
	mustUser(t, "alice")
	mustUser(t, "bob")

	if _, err := CreateGroup("team"); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := CreateGroup("team"); !errors.Is(err, ErrGroupExists) {
		t.Errorf("duplicate: %v, want ErrGroupExists", err)
	}

	if _, err := AddGroupMember("team", "ghost"); !errors.Is(err, ErrUserNotFound) {
		t.Errorf("unknown member: %v, want ErrUserNotFound", err)
	}
	if _, err := AddGroupMember("nope", "alice"); !errors.Is(err, ErrGroupNotFound) {
		t.Errorf("unknown group: %v, want ErrGroupNotFound", err)
	}

	for _, name := range []string{"bob", "alice", "alice"} {
		if _, err := AddGroupMember("team", name); err != nil {
			t.Fatalf("add %s: %v", name, err)
		}
	}
	group, err := GetGroup("team")
	if err != nil || !slices.Equal(group.Members, []string{"alice", "bob"}) {
		t.Fatalf("group = %+v, %v: want members alice and bob once each", group, err)
	}

	if _, err := RemoveGroupMember("team", "bob"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := RemoveGroupMember("team", "bob"); !errors.Is(err, ErrNotMember) {
		t.Errorf("remove twice: %v, want ErrNotMember", err)
	}

	if err := DeleteGroup("team"); err != nil {
		t.Fatalf("delete group: %v", err)
	}
	alice, err := GetUser("alice")
	if err != nil || len(alice.Groups) != 0 {
		t.Errorf("alice after the group is deleted = %+v, %v: want no group", alice, err)
	}
}

func TestDeleteGroupRemovesItsPolicies(t *testing.T) {
	setup(t)
	mustPolicy(t, "read", readAlpha)
	mustUser(t, "alice")
	if _, err := CreateGroup("team"); err != nil {
		t.Fatalf("create group: %v", err)
	}
	if _, err := AttachGroupPolicy("team", "read"); err != nil {
		t.Fatalf("attach: %v", err)
	}
	if _, err := AddGroupMember("team", "alice"); err != nil {
		t.Fatalf("add member: %v", err)
	}

	if got := decide(t, "alice", "s3:GetObject", "arn:aws:s3:::alpha/doc"); got != policy.Allowed {
		t.Fatalf("through the group: %v", got)
	}
	if err := DeleteGroup("team"); err != nil {
		t.Fatalf("delete group: %v", err)
	}
	if got := decide(t, "alice", "s3:GetObject", "arn:aws:s3:::alpha/doc"); got != policy.NotApplicable {
		t.Errorf("after the group is deleted: %v, want not applicable", got)
	}
}

func TestUpdatePolicyKeepsTheCreationTimeAndRefusesUnknownPolicies(t *testing.T) {
	setup(t)

	created, err := CreatePolicy("readers", []byte(readAlpha))
	if err != nil {
		t.Fatalf("CreatePolicy: %v", err)
	}

	updated, err := UpdatePolicy("readers", []byte(readBetaDocument))
	if err != nil {
		t.Fatalf("UpdatePolicy: %v", err)
	}
	if updated.CreatedAt != created.CreatedAt || string(updated.Document) != readBetaDocument {
		t.Fatalf("updated = %+v, want the new document and the original creation time", updated)
	}

	if _, err := UpdatePolicy("missing", []byte(readBetaDocument)); !errors.Is(err, ErrPolicyNotFound) {
		t.Fatalf("UpdatePolicy on an unknown policy = %v, want ErrPolicyNotFound", err)
	}
	if _, err := UpdatePolicy("readers", []byte("{")); err == nil {
		t.Fatal("a malformed document was accepted")
	}

	got, err := GetPolicy("readers")
	if err != nil || string(got.Document) != readBetaDocument {
		t.Fatalf("after a refused update the policy is %+v (%v), want the previous document", got, err)
	}
}

const readBetaDocument = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::beta/*"}]}`
