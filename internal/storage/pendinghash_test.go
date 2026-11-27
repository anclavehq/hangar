package storage

import (
	"encoding/json"
	"testing"
)

func TestNeedsObjectHashMatchesListEntry(t *testing.T) {
	tests := []struct {
		name string
		meta *Metadatas
	}{
		{name: "hashed object", meta: &Metadatas{Key: "k", ObjectHash: liveTestHash("x"), ETag: "e"}},
		{name: "pending object", meta: &Metadatas{Key: "k", ETag: "e", Size: 10}},
		{name: "pending delete marker", meta: &Metadatas{Key: "k", IsDeleteMarker: true}},
		{name: "pending with v3 chunks", meta: &Metadatas{Key: "k", ChunkHashes: []string{"0123456789abcdef0123456789abcdef.v3"}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.meta)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}

			for format, record := range map[string][]byte{"binary": encodeMetadata(tc.meta), "json": raw} {
				entry, err := DecodeListEntry(record)
				if err != nil {
					t.Fatalf("%s DecodeListEntry: %v", format, err)
				}
				want := !entry.IsDeleteMarker && entry.ObjectHash == ""
				if got := needsObjectHash(record); got != want {
					t.Fatalf("%s needsObjectHash=%v want %v", format, got, want)
				}
			}
		})
	}
}
