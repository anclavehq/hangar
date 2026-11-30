package sse

import (
	"bytes"
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func TestKeyringBootstrap(t *testing.T) {
	tests := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{
			name: "bootstrap-seed-default",
			fn: func(t *testing.T) {
				master := bytes.Repeat([]byte{1}, 32)
				if err := Bootstrap(master); err != nil {
					t.Fatalf("bootstrap: %v", err)
				}
				k, err := KeyBytes("")
				if err != nil {
					t.Fatalf("default key: %v", err)
				}
				if !bytes.Equal(k, master) {
					t.Fatal("master mismatch")
				}
				keys, err := List()
				if err != nil || len(keys) != 1 || keys[0].ID != defaultKeyID {
					t.Fatalf("list=%+v err=%v", keys, err)
				}
			},
		},
		{
			name: "bootstrap-empty-noop",
			fn: func(t *testing.T) {
				if err := Bootstrap(nil); err != nil {
					t.Fatalf("bootstrap: %v", err)
				}
				if _, err := KeyBytes(defaultKeyID); !errors.Is(err, ErrKeyNotFound) {
					t.Fatalf("err=%v want ErrKeyNotFound", err)
				}
			},
		},
		{
			name: "bootstrap-replaces-changed-master",
			fn: func(t *testing.T) {
				if err := Bootstrap(bytes.Repeat([]byte{7}, 32)); err != nil {
					t.Fatalf("bootstrap: %v", err)
				}
				next := bytes.Repeat([]byte{8}, 32)
				if err := Bootstrap(next); err != nil {
					t.Fatalf("second bootstrap: %v", err)
				}
				k, err := KeyBytes(defaultKeyID)
				if err != nil || !bytes.Equal(k, next) {
					t.Fatalf("default key not updated: err=%v", err)
				}
			},
		},
		{
			name: "unknown-key",
			fn: func(t *testing.T) {
				if _, err := KeyBytes("does-not-exist"); !errors.Is(err, ErrKeyNotFound) {
					t.Fatalf("err=%v want ErrKeyNotFound", err)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			config.SetMasterKeyForTest(bytes.Repeat([]byte{9}, 32))
			t.Cleanup(func() { config.SetMasterKeyForTest(nil) })
			tt.fn(t)
		})
	}
}

func TestKeyringStoredCiphertext(t *testing.T) {
	testutil.SetupDB(t)
	config.SetMasterKeyForTest(bytes.Repeat([]byte{9}, 32))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

	master := bytes.Repeat([]byte{3}, 32)
	if err := Bootstrap(master); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	raw, err := database.LocalStore().Get([]byte(keyPrefix + defaultKeyID))
	if err != nil {
		t.Fatalf("get raw: %v", err)
	}
	if bytes.Contains(raw, master) {
		t.Fatal("keyring stored the raw key material in cleartext")
	}

	k, err := KeyBytes(defaultKeyID)
	if err != nil {
		t.Fatalf("key bytes: %v", err)
	}
	if !bytes.Equal(k, master) {
		t.Fatal("unwrapped key does not match the master")
	}
}
