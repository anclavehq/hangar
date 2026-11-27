package sse

import (
	"bytes"
	"testing"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/testutil"
)

func TestActiveKeyCache(t *testing.T) {
	master := bytes.Repeat([]byte{4}, 32)

	tests := []struct {
		name    string
		mutate  func(t *testing.T) string
		wantErr bool
	}{
		{
			name: "served from cache without reading the store",
			mutate: func(t *testing.T) string {
				if err := database.LocalStore().Delete([]byte(activeKey)); err != nil {
					t.Fatalf("delete active pointer: %v", err)
				}
				return defaultKeyID
			},
		},
		{
			name: "rotation invalidates the cached key",
			mutate: func(t *testing.T) string {
				id, err := Rotate()
				if err != nil {
					t.Fatalf("Rotate: %v", err)
				}
				return id
			},
		},
		{
			name: "master key change invalidates the cached key",
			mutate: func(t *testing.T) string {
				config.SetMasterKeyForTest(bytes.Repeat([]byte{8}, 32))
				return ""
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupDB(t)
			config.SetMasterKeyForTest(bytes.Repeat([]byte{9}, 32))
			t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

			if err := Bootstrap(master); err != nil {
				t.Fatalf("Bootstrap: %v", err)
			}
			if _, _, err := ActiveKey(); err != nil {
				t.Fatalf("warm ActiveKey: %v", err)
			}

			wantID := tt.mutate(t)

			id, key, err := ActiveKey()
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ActiveKey after mutation: want error, got id=%q", id)
				}
				return
			}
			if err != nil {
				t.Fatalf("ActiveKey after mutation: %v", err)
			}
			if id != wantID {
				t.Fatalf("ActiveKey id=%q, want %q", id, wantID)
			}
			if len(key) != 32 {
				t.Fatalf("ActiveKey returned %d key bytes, want 32", len(key))
			}

			key[0] ^= 0xff
			_, again, err := ActiveKey()
			if err != nil {
				t.Fatalf("ActiveKey reread: %v", err)
			}
			if bytes.Equal(again, key) {
				t.Fatalf("caller mutation leaked into the cached key")
			}
		})
	}
}
