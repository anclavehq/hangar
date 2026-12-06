package cluster

import (
	"context"
	"testing"
	"time"
)

func TestTombstonePurge(t *testing.T) {
	old := clockAt(time.Now().Add(-2 * metadataTombstoneMinAge))

	tests := []struct {
		name    string
		prepare func(tc *metadataTestCluster)
		dropped int
	}{
		{name: "no owner holds the record", prepare: func(*metadataTestCluster) {}, dropped: 1},
		{name: "an owner holds an older copy", prepare: func(tc *metadataTestCluster) { tc.peers["a"].seed("k", "stale", old-10) }, dropped: 0},
		{name: "an owner holds a newer copy", prepare: func(tc *metadataTestCluster) { tc.peers["a"].seed("k", "newer", old+10) }, dropped: 1},
		{name: "an owner is down", prepare: func(tc *metadataTestCluster) { tc.setStatus("b", StatusDown) }, dropped: 0},
		{name: "a member has not handed off", prepare: func(tc *metadataTestCluster) { tc.setSynced("b", 0) }, dropped: 0},
		{name: "a down member had not handed off", prepare: func(tc *metadataTestCluster) {
			tc.setSynced("c", 0)
			tc.setStatus("c", StatusDown)
		}, dropped: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tc := startMetadataTestCluster(t, "a", "b", "c")
			mustApplyMetadata(t, tc.store.replica, metadataRecordAt(old, "x", ""))
			tt.prepare(tc)

			dropped, err := tc.runtime.purgeMetadataTombstones(context.Background())
			if err != nil {
				t.Fatalf("purge: %v", err)
			}
			if dropped != tt.dropped {
				t.Fatalf("dropped %d tombstones, want %d", dropped, tt.dropped)
			}
		})
	}
}

func TestTombstonePurgeKeepsARecentTombstone(t *testing.T) {
	tc := startMetadataTestCluster(t, "a", "b", "c")
	mustApplyMetadata(t, tc.store.replica, metadataRecordAt(clockAt(time.Now()), "x", ""))

	dropped, err := tc.runtime.purgeMetadataTombstones(context.Background())
	if err != nil || dropped != 0 {
		t.Fatalf("purge of a fresh tombstone: dropped %d, err %v", dropped, err)
	}
}
