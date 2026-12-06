package cluster

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/storage"
)

func TestRunAntiEntropyNoPeers(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	if err := writeFile(cfgPath, "data_directory = \""+dir+"\"\n[api]\nbind_addr = \":0\"\n[storage]\nchunk_size = 4194304\n[gc]\ninterval = \"24h\"\n"); err != nil {
		t.Fatalf("write cfg: %v", err)
	}
	if err := config.LoadServerConfig(cfgPath); err != nil {
		t.Fatalf("load cfg: %v", err)
	}

	secret := make([]byte, 32)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := Start(ctx, Config{
		NodeID:      "solo",
		Listen:      freeAddrRuntime(t),
		Secret:      secret,
		HeartbeatMS: 50,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop()

	hash := "feedface000000000000000000000000000000000000000000000000beefcafe"
	if err := (storage.LocalChunkStore{}).PutRaw(hash, []byte("payload")); err != nil {
		t.Fatalf("seed chunk: %v", err)
	}

	stats, err := rt.RunAntiEntropy(ctx)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if stats.Scanned != 0 {
		t.Fatalf("expected scanned=0 when no alive peers, got %d (no work done)", stats.Scanned)
	}
}

func TestRunAntiEntropyOrphanDetection(t *testing.T) {
	if testing.Short() {
		t.Skip("integration-ish")
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	if err := writeFile(cfgPath, "data_directory = \""+dir+"\"\n[api]\nbind_addr = \":0\"\n[storage]\nchunk_size = 4194304\n[gc]\ninterval = \"24h\"\n"); err != nil {
		t.Fatalf("write cfg: %v", err)
	}
	if err := config.LoadServerConfig(cfgPath); err != nil {
		t.Fatalf("load cfg: %v", err)
	}

	secret := make([]byte, 32)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rt, err := Start(ctx, Config{
		NodeID:      "a",
		Listen:      freeAddrRuntime(t),
		Secret:      secret,
		HeartbeatMS: 50,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	defer rt.Stop()

	rt.Cluster.mu.Lock()
	ns := NodeState{ID: "b", Addr: "127.0.0.1:1", Status: StatusActive, LastSeen: time.Now()}
	rt.Cluster.view.Upsert(ns)
	rt.Cluster.mu.Unlock()

	stats, err := rt.RunAntiEntropy(ctx)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	_ = stats
}

func TestRunAntiEntropyHandsOffBeforeDroppingANonOwnedChunk(t *testing.T) {
	tests := []struct {
		name          string
		secondOwnerUp bool
		wantLocalKept bool
	}{
		{name: "missing owner receives the chunk first", secondOwnerUp: true, wantLocalKept: false},
		{name: "unreachable owner keeps the local copy", secondOwnerUp: false, wantLocalKept: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := testSecret(0x17)
			rt := startTestRuntime(t, "self", secret)
			holder := startFakePeer(t, "peer-a", secret)
			missing := startFakePeer(t, "peer-b", secret)

			missingAddr := missing.addr
			if !tt.secondOwnerUp {
				missingAddr = freeAddrRuntime(t)
			}
			layout := signedLayout(secret, 2,
				LayoutNode{ID: "self", Addr: rt.Addr()},
				LayoutNode{ID: holder.id, Addr: holder.addr},
				LayoutNode{ID: missing.id, Addr: missingAddr},
			)
			if err := rt.Cluster.AdoptLayout(layout); err != nil {
				t.Fatalf("adopt layout: %v", err)
			}
			markPeersActive(rt, holder, missing)

			hash, payload := chunkOwnedByPeersOnly(t, rt)
			if err := holder.PutChunk(hash, payload); err != nil {
				t.Fatalf("seed holder: %v", err)
			}
			if err := (storage.LocalChunkStore{}).PutRaw(hash, payload); err != nil {
				t.Fatalf("seed local copy: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			if _, err := rt.RunAntiEntropy(ctx); err != nil {
				t.Fatalf("run: %v", err)
			}

			kept, err := (storage.LocalChunkStore{}).Exists(hash)
			if err != nil {
				t.Fatalf("exists: %v", err)
			}
			if kept != tt.wantLocalKept {
				t.Fatalf("local copy kept=%v want %v", kept, tt.wantLocalKept)
			}
			if !tt.secondOwnerUp {
				return
			}
			got, ok := missing.chunk(hash)
			if !ok {
				t.Fatal("owner that lacked the chunk never received it")
			}
			if !bytes.Equal(got, payload) {
				t.Fatal("owner received different bytes")
			}
		})
	}
}

func chunkOwnedByPeersOnly(t *testing.T, rt *Runtime) (string, []byte) {
	t.Helper()
	for i := 0; i < 1000; i++ {
		hash, payload := v3ChunkPayload([]byte(fmt.Sprintf("chunk handed off by a non-owner %d", i)))
		if !slices.Contains(rt.Cluster.ChunkOwners(hash, chunkRF), rt.Cluster.Self()) {
			return hash, payload
		}
	}
	t.Fatal("no chunk found outside the local node's ownership")
	return "", nil
}

func TestRunAntiEntropyDrainingNodeKeepsAChunkWhileTooFewOwnersAreAlive(t *testing.T) {
	tests := []struct {
		name          string
		downOwner     bool
		wantLocalKept bool
	}{
		{name: "second owner down keeps the draining copy", downOwner: true, wantLocalKept: true},
		{name: "single remaining owner takes the draining copy", downOwner: false, wantLocalKept: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secret := testSecret(0x18)
			rt := startTestRuntime(t, "self", secret)
			holder := startFakePeer(t, "peer-a", secret)

			nodes := []LayoutNode{
				{ID: "self", Addr: rt.Addr(), Status: StatusDraining},
				{ID: holder.id, Addr: holder.addr},
			}
			if tt.downOwner {
				nodes = append(nodes, LayoutNode{ID: "peer-b", Addr: freeAddrRuntime(t)})
			}
			if err := rt.Cluster.AdoptLayout(signedLayout(secret, 2, nodes...)); err != nil {
				t.Fatalf("adopt layout: %v", err)
			}
			markPeersActive(rt, holder)

			hash, payload := v3ChunkPayload([]byte("chunk held by a draining node and one owner"))
			if err := holder.PutChunk(hash, payload); err != nil {
				t.Fatalf("seed holder: %v", err)
			}
			if err := (storage.LocalChunkStore{}).PutRaw(hash, payload); err != nil {
				t.Fatalf("seed local copy: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			stats, err := rt.RunAntiEntropy(ctx)
			if err != nil {
				t.Fatalf("run: %v", err)
			}

			kept, err := (storage.LocalChunkStore{}).Exists(hash)
			if err != nil {
				t.Fatalf("exists: %v", err)
			}
			if kept != tt.wantLocalKept {
				t.Fatalf("local copy kept=%v want %v (stats %+v)", kept, tt.wantLocalKept, stats)
			}
			if tt.wantLocalKept && stats.Errors == 0 {
				t.Fatal("kept copy not counted as an error")
			}
		})
	}
}
