package cluster

import (
	"errors"
	"testing"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/storage"
)

func TestEscapedKeyMovesToItsDecodedName(t *testing.T) {
	tc := startLedgerTestCluster(t)
	seedLedger(t, tc, "b")
	if err := tc.store.PutRaw("b", "a%28b%29", objectValue(t, 10)); err != nil {
		t.Fatalf("put escaped: %v", err)
	}
	if err := tc.store.PutRaw("b", "plain", objectValue(t, 5)); err != nil {
		t.Fatalf("put plain: %v", err)
	}

	escaped, err := tc.store.escapedKeys("b")
	if err != nil || len(escaped) != 1 || escaped[0] != "a%28b%29" {
		t.Fatalf("escaped keys = %v, %v; want [a%%28b%%29]", escaped, err)
	}
	moved, err := tc.store.renameEscapedKey("b", "a%28b%29")
	if err != nil || !moved {
		t.Fatalf("rename = %v, %v", moved, err)
	}

	raw, err := tc.store.GetRaw("b", "a(b)")
	if err != nil {
		t.Fatalf("read decoded: %v", err)
	}
	record, err := storage.DecodeMetadata(raw)
	if err != nil || record.Key != "a(b)" || record.Size != 10 {
		t.Fatalf("decoded record = %+v, %v; want key a(b) of 10 bytes", record, err)
	}
	if _, err := tc.store.GetRaw("b", "a%28b%29"); !errors.Is(err, pebble.ErrNotFound) {
		t.Fatalf("escaped record after the rename: err=%v, want not found", err)
	}
}

func TestEscapedKeyCollidingWithItsDecodedNameIsKept(t *testing.T) {
	tc := startLedgerTestCluster(t)
	for _, key := range []string{"a%28b%29", "a(b)"} {
		if err := tc.store.PutRaw("b", key, objectValue(t, 1)); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}

	moved, err := tc.store.renameEscapedKey("b", "a%28b%29")
	if err != nil || moved {
		t.Fatalf("rename over an existing decoded key = %v, %v; want kept", moved, err)
	}
	for _, key := range []string{"a%28b%29", "a(b)"} {
		if _, err := tc.store.GetRaw("b", key); err != nil {
			t.Fatalf("%s after a colliding rename: %v", key, err)
		}
	}
}
