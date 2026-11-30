package storage

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/zeebo/blake3"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/testutil"
)

func liveTestHash(tag string) string {
	sum := blake3.Sum256([]byte(tag))
	return hex.EncodeToString(sum[:])
}

func TestBuildLiveChunkSetMarksEveryRecordFamily(t *testing.T) {
	testutil.SetupDB(t)

	current := liveTestHash("current")
	archived := liveTestHash("archived")
	part := liveTestHash("part")
	nonHex := "not-a-hex-hash"

	if err := StoreMetadataInBucket("b", &Metadatas{Key: "k", ChunkHashes: []string{current, nonHex}}); err != nil {
		t.Fatalf("StoreMetadataInBucket: %v", err)
	}
	if err := StoreObjectVersion("b", &Metadatas{Key: "k", VersionID: "v1", ChunkHashes: []string{archived}}); err != nil {
		t.Fatalf("StoreObjectVersion: %v", err)
	}
	if err := StoreMultipartPart("b", "k", "u1", &MultipartPart{PartNumber: 1, ChunkHashes: []string{part}}); err != nil {
		t.Fatalf("StoreMultipartPart: %v", err)
	}

	live, err := BuildLiveChunkSet()
	if err != nil {
		t.Fatalf("BuildLiveChunkSet: %v", err)
	}

	tests := []struct {
		name string
		hash string
		want bool
	}{
		{"current metadata chunk", current, true},
		{"version record chunk", archived, true},
		{"multipart part chunk", part, true},
		{"non hex hash", nonHex, true},
		{"unreferenced chunk", liveTestHash("garbage"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := live.MayContain(tt.hash); got != tt.want {
				t.Errorf("MayContain(%s): got=%v want=%v", tt.hash, got, tt.want)
			}
		})
	}
}

func TestBuildLiveChunkSetHasNoFalseNegatives(t *testing.T) {
	testutil.SetupDB(t)

	const objects = 300
	hashes := make([]string, 0, objects)
	for i := 0; i < objects; i++ {
		h := liveTestHash(fmt.Sprintf("obj-%05d", i))
		hashes = append(hashes, h)
		if err := StoreMetadataInBucket("b", &Metadatas{Key: fmt.Sprintf("k%05d", i), ChunkHashes: []string{h}}); err != nil {
			t.Fatalf("StoreMetadataInBucket: %v", err)
		}
	}

	live, err := BuildLiveChunkSet()
	if err != nil {
		t.Fatalf("BuildLiveChunkSet: %v", err)
	}
	for _, h := range hashes {
		if !live.MayContain(h) {
			t.Fatalf("live chunk %s missing from live set", h)
		}
	}
}

func TestBuildLiveChunkSetFailsOnUndecodableRecord(t *testing.T) {
	testutil.SetupDB(t)

	if err := database.LocalStore().Put([]byte("version:b/k\x00v1"), []byte("{broken")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	_, err := BuildLiveChunkSet()
	if err == nil {
		t.Fatal("BuildLiveChunkSet succeeded on a corrupt record, want error")
	}
	if !strings.Contains(err.Error(), "decode record") {
		t.Errorf("error does not name the corrupt record: %v", err)
	}
}

func TestBuildLiveChunkSetWithoutDatabase(t *testing.T) {
	testutil.SetupDB(t)
	if err := database.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := BuildLiveChunkSet(); !errors.Is(err, ErrDatabaseClosed) {
		t.Errorf("err=%v want=ErrDatabaseClosed", err)
	}
}
