package sse

import (
	"bytes"
	"errors"
	"regexp"
	"testing"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/testutil"
)

func setupKMS(t *testing.T) {
	t.Helper()
	testutil.SetupDB(t)
	config.SetMasterKeyForTest(bytes.Repeat([]byte{5}, 32))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })
}

func TestCreateKMSKey(t *testing.T) {
	uuidPattern := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	tests := []struct {
		name        string
		id          string
		description string
		wantErr     error
		check       func(t *testing.T, k *KMSKey)
	}{
		{
			name:        "named key",
			id:          "team/app_key-1",
			description: "application data",
			check: func(t *testing.T, k *KMSKey) {
				if k.ID != "team/app_key-1" || k.Description != "application data" || !k.Enabled || k.CreatedAt == 0 {
					t.Fatalf("key=%+v", k)
				}
			},
		},
		{
			name: "generated id",
			check: func(t *testing.T, k *KMSKey) {
				if !uuidPattern.MatchString(k.ID) {
					t.Fatalf("generated id %q is not a UUID", k.ID)
				}
			},
		},
		{name: "invalid characters", id: "bad key!", wantErr: ErrKMSKeyIDInvalid},
		{name: "alias prefix", id: "alias/app", wantErr: ErrKMSKeyIDInvalid},
		{name: "too long", id: string(bytes.Repeat([]byte{'a'}, kmsKeyIDMaxLen+1)), wantErr: ErrKMSKeyIDInvalid},
		{name: "description too long", id: "k", description: string(bytes.Repeat([]byte{'d'}, kmsDescriptionMax+1)), wantErr: ErrKMSDescriptionTooLong},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupKMS(t)

			k, err := CreateKMSKey(tt.id, tt.description)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err=%v want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			tt.check(t, k)
		})
	}
}

func TestCreateKMSKeyDuplicate(t *testing.T) {
	setupKMS(t)

	if _, err := CreateKMSKey("dup", ""); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if _, err := CreateKMSKey("dup", ""); !errors.Is(err, ErrKMSKeyExists) {
		t.Fatalf("second create err=%v want ErrKMSKeyExists", err)
	}
}

func TestCreateKMSKeyWithoutMasterKey(t *testing.T) {
	testutil.SetupDB(t)
	config.SetMasterKeyForTest(nil)

	if _, err := CreateKMSKey("k", ""); !errors.Is(err, ErrKeyringMasterMissing) {
		t.Fatalf("err=%v want ErrKeyringMasterMissing", err)
	}
}

func TestKMSKeyMaterialStoredWrapped(t *testing.T) {
	setupKMS(t)

	if _, err := CreateKMSKey("wrapped", ""); err != nil {
		t.Fatalf("create: %v", err)
	}

	material, err := KMSKeyMaterial("wrapped")
	if err != nil {
		t.Fatalf("material: %v", err)
	}
	if len(material) != 32 {
		t.Fatalf("material length=%d want 32", len(material))
	}

	raw, err := database.LocalStore().Get([]byte(kmsKeyPrefix + "wrapped"))
	if err != nil {
		t.Fatalf("raw get: %v", err)
	}
	if bytes.Contains(raw, material) {
		t.Fatal("kms key material stored in cleartext")
	}
}

func TestKMSKeyEnableDisable(t *testing.T) {
	tests := []struct {
		name        string
		ops         []func(id string) (*KMSKey, error)
		wantEnabled bool
		wantErr     error
	}{
		{name: "disable", ops: []func(string) (*KMSKey, error){DisableKMSKey}, wantEnabled: false, wantErr: ErrKMSKeyDisabled},
		{name: "disable then enable", ops: []func(string) (*KMSKey, error){DisableKMSKey, EnableKMSKey}, wantEnabled: true},
		{name: "enable twice", ops: []func(string) (*KMSKey, error){EnableKMSKey, EnableKMSKey}, wantEnabled: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupKMS(t)

			if _, err := CreateKMSKey("toggle", ""); err != nil {
				t.Fatalf("create: %v", err)
			}

			var last *KMSKey
			for _, op := range tt.ops {
				k, err := op("toggle")
				if err != nil {
					t.Fatalf("op: %v", err)
				}
				last = k
			}
			if last.Enabled != tt.wantEnabled {
				t.Fatalf("enabled=%v want %v", last.Enabled, tt.wantEnabled)
			}

			keys, err := ListKMSKeys()
			if err != nil || len(keys) != 1 || keys[0].Enabled != tt.wantEnabled {
				t.Fatalf("list=%+v err=%v", keys, err)
			}

			if _, err := KMSKeyMaterial("toggle"); !errors.Is(err, tt.wantErr) {
				t.Fatalf("material err=%v want %v", err, tt.wantErr)
			}
		})
	}
}

func TestKMSKeyUnknown(t *testing.T) {
	setupKMS(t)

	tests := []struct {
		name string
		fn   func() error
	}{
		{name: "enable", fn: func() error { _, err := EnableKMSKey("missing"); return err }},
		{name: "disable", fn: func() error { _, err := DisableKMSKey("missing"); return err }},
		{name: "material", fn: func() error { _, err := KMSKeyMaterial("missing"); return err }},
		{name: "write with named key", fn: func() error { _, _, err := ResolveKMSKeyForWrite("missing"); return err }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.fn(); !errors.Is(err, ErrKMSKeyNotFound) {
				t.Fatalf("err=%v want ErrKMSKeyNotFound", err)
			}
		})
	}
}

func TestListKMSKeys(t *testing.T) {
	setupKMS(t)

	keys, err := ListKMSKeys()
	if err != nil || len(keys) != 0 {
		t.Fatalf("empty list=%+v err=%v", keys, err)
	}

	for _, id := range []string{"a", "b"} {
		if _, err := CreateKMSKey(id, "desc-"+id); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}

	keys, err = ListKMSKeys()
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(keys) != 2 || keys[0].ID != "a" || keys[1].ID != "b" || keys[1].Description != "desc-b" {
		t.Fatalf("keys=%+v", keys)
	}
}

func TestResolveKMSKeyForWriteDefault(t *testing.T) {
	setupKMS(t)

	id, first, err := ResolveKMSKeyForWrite("")
	if err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if id != DefaultKMSKeyID {
		t.Fatalf("id=%q want %q", id, DefaultKMSKeyID)
	}

	_, second, err := ResolveKMSKeyForWrite(DefaultKMSKeyID)
	if err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("default key material changed between requests")
	}

	keys, err := ListKMSKeys()
	if err != nil || len(keys) != 1 || keys[0].ID != DefaultKMSKeyID {
		t.Fatalf("keys=%+v err=%v", keys, err)
	}

	if _, err := DisableKMSKey(DefaultKMSKeyID); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, _, err := ResolveKMSKeyForWrite(""); !errors.Is(err, ErrKMSKeyDisabled) {
		t.Fatalf("disabled default err=%v want ErrKMSKeyDisabled", err)
	}
}

func TestDefaultKMSKeyIsDerivedFromMasterKey(t *testing.T) {
	setupKMS(t)
	_, first, err := ResolveKMSKeyForWrite("")
	if err != nil {
		t.Fatalf("first node: %v", err)
	}

	setupKMS(t)
	_, second, err := ResolveKMSKeyForWrite("")
	if err != nil {
		t.Fatalf("second node: %v", err)
	}

	if !bytes.Equal(first, second) {
		t.Fatal("two nodes with the same master key created different default kms keys")
	}
}

func TestParseKMSKeyReference(t *testing.T) {
	tests := []struct {
		name    string
		ref     string
		want    string
		wantErr bool
	}{
		{name: "bare id", ref: "app-key", want: "app-key"},
		{name: "bare id with slash", ref: "team/app", want: "team/app"},
		{name: "alias", ref: "alias/app-key", want: "app-key"},
		{name: "key arn", ref: "arn:aws:kms:us-east-1:111122223333:key/app-key", want: "app-key"},
		{name: "alias arn", ref: "arn:aws:kms:eu-west-3:111122223333:alias/app-key", want: "app-key"},
		{name: "non kms arn", ref: "arn:aws:s3:us-east-1:111122223333:key/app-key", wantErr: true},
		{name: "arn without resource type", ref: "arn:aws:kms:us-east-1:111122223333:app-key", wantErr: true},
		{name: "invalid characters", ref: "app key", wantErr: true},
		{name: "empty alias", ref: "alias/", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseKMSKeyReference(tt.ref)
			if tt.wantErr {
				if !errors.Is(err, ErrKMSKeyIDInvalid) {
					t.Fatalf("err=%v want ErrKMSKeyIDInvalid", err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("got=%q err=%v want %q", got, err, tt.want)
			}
		})
	}
}
