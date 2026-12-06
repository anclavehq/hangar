package cluster

import (
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

func metadataRecordAt(clock uint64, origin, value string) *rpc.MetadataRecord {
	record := &rpc.MetadataRecord{Bucket: "b", Key: "k", Clock: clock, Origin: origin}
	if value == "" {
		record.Tombstone = true
	} else {
		record.Metadata = []byte(value)
	}
	return record
}

func mustApplyMetadata(t *testing.T, replica *metadataReplica, record *rpc.MetadataRecord) bool {
	t.Helper()
	applied, _, err := replica.apply(record)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return applied
}

func mustReadMetadata(t *testing.T, replica *metadataReplica) *rpc.MetadataRecord {
	t.Helper()
	record, err := replica.read("b", "k")
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return record
}

func TestMetadataReplicaKeepsTheNewestBallotWhateverTheOrder(t *testing.T) {
	setupWALDB(t)
	replica := newMetadataReplica(time.Now)
	base := clockAt(time.Now())

	mustApplyMetadata(t, replica, metadataRecordAt(base+2, "a", "new"))
	if mustApplyMetadata(t, replica, metadataRecordAt(base+1, "b", "old")) {
		t.Fatal("an older write replaced a newer one")
	}

	got := mustReadMetadata(t, replica)
	if string(got.Metadata) != "new" || got.Clock != base+2 || got.Origin != "a" {
		t.Fatalf("record = %q at %d from %s, want new at %d from a", got.Metadata, got.Clock, got.Origin, base+2)
	}
}

func TestMetadataTombstoneOutranksAnOlderWrite(t *testing.T) {
	setupWALDB(t)
	replica := newMetadataReplica(time.Now)
	base := clockAt(time.Now())

	mustApplyMetadata(t, replica, metadataRecordAt(base+2, "a", ""))
	mustApplyMetadata(t, replica, metadataRecordAt(base+1, "b", "stale"))

	got := mustReadMetadata(t, replica)
	if !got.Found || !got.Tombstone || got.Metadata != nil {
		t.Fatalf("record = found %v tombstone %v value %q, want a tombstone", got.Found, got.Tombstone, got.Metadata)
	}
}

func TestMetadataWALReplaysOnlyNewerRecords(t *testing.T) {
	setupWALDB(t)
	writer := newMetadataReplica(time.Now)
	base := clockAt(time.Now())
	mustApplyMetadata(t, writer, metadataRecordAt(base+1, "a", "v1"))

	var entries []*WALEntry
	if err := ScanWAL(0, 0, func(e *WALEntry) bool {
		entries = append(entries, e)
		return true
	}); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("WAL holds %d entries, want 1", len(entries))
	}

	mustApplyMetadata(t, writer, metadataRecordAt(base+5, "b", "v2"))
	owned := func(string, string) bool { return true }
	if err := writer.applyWALEntry(entries[0], owned); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := mustReadMetadata(t, writer); string(got.Metadata) != "v2" {
		t.Fatalf("replaying an older entry left %q, want v2", got.Metadata)
	}
}

func TestMetadataWALSkipsRecordsOwnedElsewhere(t *testing.T) {
	setupWALDB(t)
	writer := newMetadataReplica(time.Now)
	mustApplyMetadata(t, writer, metadataRecordAt(clockAt(time.Now())+1, "a", "v1"))

	var entries []*WALEntry
	if err := ScanWAL(0, 0, func(e *WALEntry) bool {
		entries = append(entries, e)
		return true
	}); err != nil {
		t.Fatalf("scan: %v", err)
	}

	reader := newMetadataReplica(time.Now)
	if err := reader.dropCopy("b", "k", recordBallot(mustReadMetadata(t, writer))); err != nil {
		t.Fatalf("drop: %v", err)
	}
	notOwned := func(string, string) bool { return false }
	if err := reader.applyWALEntry(entries[0], notOwned); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := mustReadMetadata(t, reader); got.Found {
		t.Fatalf("a record this node does not own was replayed: %q", got.Metadata)
	}
}

func TestMetadataRecordWithoutBallotIsRefused(t *testing.T) {
	setupWALDB(t)
	replica := newMetadataReplica(time.Now)

	if _, _, err := replica.apply(&rpc.MetadataRecord{Bucket: "b", Key: "k", Metadata: []byte("v")}); err == nil {
		t.Fatal("a record without a ballot was applied")
	}
}

func TestMetadataQuorums(t *testing.T) {
	tests := []struct{ copies, tolerance, write, read int }{
		{copies: 1, tolerance: 1, write: 1, read: 1},
		{copies: 2, tolerance: 1, write: 2, read: 1},
		{copies: 3, tolerance: 1, write: 2, read: 2},
		{copies: 4, tolerance: 2, write: 3, read: 2},
		{copies: 5, tolerance: 2, write: 3, read: 3},
	}
	for _, tt := range tests {
		w, r := metadataWriteQuorum(tt.copies, tt.tolerance), metadataReadQuorum(tt.copies, tt.tolerance)
		if w != tt.write || r != tt.read {
			t.Errorf("%d copies tolerating %d: W=%d R=%d, want W=%d R=%d", tt.copies, tt.tolerance, w, r, tt.write, tt.read)
		}
	}
}
