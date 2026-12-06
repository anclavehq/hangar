package cluster

import (
	"bytes"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

func TestHybridClock(t *testing.T) {
	clock := newManualClock()
	hlc := newHybridClock(clock.Now)

	first := hlc.next()
	clock.advance(-time.Hour)
	second := hlc.next()
	if second <= first {
		t.Fatalf("clock went back with the wall clock: %d after %d", second, first)
	}

	future := clockAt(clock.Now().Add(time.Minute))
	hlc.observe(future)
	if next := hlc.next(); next <= future {
		t.Fatalf("next %d does not pass the observed clock %d", next, future)
	}

	clock.advance(2 * time.Hour)
	if next := hlc.next(); clockTime(next) != clock.Now() {
		t.Fatalf("clock %s does not follow the wall clock %s once it moves ahead", clockTime(next), clock.Now())
	}
}

func TestSupersedes(t *testing.T) {
	tests := []struct {
		name     string
		incoming ballot
		current  *rpc.RecordState
		want     bool
	}{
		{name: "any ballot beats a record without state", incoming: ballot{clock: 1, origin: "a"}, want: true},
		{name: "older put loses", incoming: ballot{clock: 5, origin: "a"}, current: &rpc.RecordState{Clock: 6, Origin: "a"}, want: false},
		{name: "same ballot is a replay", incoming: ballot{clock: 6, origin: "a"}, current: &rpc.RecordState{Clock: 6, Origin: "a"}, want: false},
		{name: "tombstone beats an older put", incoming: ballot{clock: 7, origin: "b"}, current: &rpc.RecordState{Clock: 6, Origin: "a"}, want: true},
		{name: "older put loses to a tombstone", incoming: ballot{clock: 5, origin: "b"}, current: &rpc.RecordState{Clock: 6, Origin: "a", Tombstone: true}, want: false},
		{name: "newer put beats a tombstone", incoming: ballot{clock: 8, origin: "a"}, current: &rpc.RecordState{Clock: 6, Origin: "b", Tombstone: true}, want: true},
		{name: "equal clocks break on the origin", incoming: ballot{clock: 6, origin: "b"}, current: &rpc.RecordState{Clock: 6, Origin: "a"}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := supersedes(tt.incoming, tt.current); got != tt.want {
				t.Fatalf("supersedes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSingleNodeWritesNoReplicationKeys(t *testing.T) {
	db := openTestDB(t)

	if err := db.Put([]byte("s3key:a"), []byte("v")); err != nil {
		t.Fatalf("put: %v", err)
	}
	if err := db.ApplyBatch([]database.BatchOp{{Key: []byte("iamuser:u"), Value: []byte("v")}, {Key: []byte("s3key:a"), Delete: true}}); err != nil {
		t.Fatalf("apply batch: %v", err)
	}
	if err := db.DeleteBatch([][]byte{[]byte("iamuser:u")}); err != nil {
		t.Fatalf("delete batch: %v", err)
	}
	if err := db.Delete([]byte("bucket:b")); err != nil {
		t.Fatalf("delete: %v", err)
	}

	for _, prefix := range []string{recordStatePrefix, logEntryPrefix, cursorPrefix, "rstate:"} {
		if n := countPrefix(t, db, prefix); n != 0 {
			t.Errorf("%d keys under %s without cluster mode", n, prefix)
		}
	}
}

func TestAugmentCommitsStateAndEntryWithTheWrite(t *testing.T) {
	l := openTestLog(t, "a", newManualClock())

	ops := []database.BatchOp{
		{Key: []byte("s3key:k1"), Value: []byte("v1")},
		{Key: []byte("usage:b"), Value: []byte("1")},
		{Key: []byte("iamuser:u"), Delete: true},
		{Key: []byte("s3key:k1"), Value: []byte("v2")},
	}
	augmented, finish, err := l.Augment(ops)
	if err != nil {
		t.Fatalf("augment: %v", err)
	}
	if finish == nil {
		t.Fatal("no finish function for a replicated write")
	}
	if l.readableSeq() != 0 {
		t.Fatalf("readable sequence %d while entry 1 is still committing", l.readableSeq())
	}

	keys := map[string][]byte{}
	for _, op := range augmented {
		keys[string(op.Key)] = op.Value
	}
	for _, want := range []string{"cst:s3key:k1", "cst:iamuser:u", string(logEntryKey(1))} {
		if _, ok := keys[want]; !ok {
			t.Errorf("batch lacks %q", want)
		}
	}
	if _, ok := keys["cst:usage:b"]; ok {
		t.Error("batch carries a state for a key that is not replicated")
	}
	if len(augmented) != len(ops)+3 {
		t.Errorf("batch has %d ops, want the %d writes plus 2 states and 1 entry", len(augmented), len(ops))
	}

	if err := l.db.ApplyBatchSilent(augmented); err != nil {
		t.Fatalf("commit: %v", err)
	}
	finish(nil)
	if l.readableSeq() != 1 {
		t.Fatalf("readable sequence %d after commit, want 1", l.readableSeq())
	}

	batch, err := l.pull(&rpc.ReplicationLogRequest{Epoch: l.epoch})
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if len(batch.Entries) != 1 {
		t.Fatalf("%d entries, want 1", len(batch.Entries))
	}
	entries, err := decodeEntries("a", batch, 0)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if n := len(entries[0].Records); n != 2 {
		t.Fatalf("entry has %d records, want the 2 replicated keys once each", n)
	}
	if got := entries[0].Records[0]; !bytes.Equal(got.Value, []byte("v2")) {
		t.Fatalf("entry keeps %q for s3key:k1, want the last write v2", got.Value)
	}
}

func TestFailedCommitReleasesItsSequence(t *testing.T) {
	l := openTestLog(t, "a", newManualClock())

	_, finish, err := l.Augment([]database.BatchOp{{Key: []byte("s3key:k"), Value: []byte("v")}})
	if err != nil {
		t.Fatalf("augment: %v", err)
	}
	finish(errors.New("disk full"))

	mustPut(t, l, "s3key:k", "v")
	if got := l.readableSeq(); got != 2 {
		t.Fatalf("readable sequence %d, want 2 past the abandoned entry", got)
	}
}

func TestPullReplicatesWritesAndDeletionsInOrder(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:k", "v1")
	mustPut(t, a, "iamuser:u", "user")
	mustPut(t, a, "s3key:k", "v2")
	mustDelete(t, a, "iamuser:u")
	if err := a.db.DeleteBatch([][]byte{[]byte("bucket:gone")}); err != nil {
		t.Fatalf("delete batch: %v", err)
	}

	if pullAll(t, a, b) {
		t.Fatal("pull asked for a resync")
	}
	assertValue(t, b, "s3key:k", "v2")
	assertAbsent(t, b, "iamuser:u")

	state, err := readRecordState(b.db, []byte("iamuser:u"))
	if err != nil || state == nil || !state.Tombstone {
		t.Fatalf("state of the deleted user = %v (%v), want a tombstone", state, err)
	}
	cursor, err := readCursor(b.db, "a")
	if err != nil || cursor.Seq != 5 || cursor.Epoch != a.epoch {
		t.Fatalf("cursor = %v (%v), want sequence 5 of epoch %d", cursor, err, a.epoch)
	}

	if n := countPrefix(t, b.db, logEntryPrefix); n != 0 {
		t.Fatalf("applying a peer's entries logged %d new entries", n)
	}
}

func TestApplyKeepsTheHigherBallot(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:k", "old")
	mustPut(t, a, "s3key:dead", "x")
	clock.advance(time.Second)
	mustPut(t, b, "s3key:k", "new")
	mustDelete(t, b, "s3key:dead")

	pullAll(t, a, b)
	assertValue(t, b, "s3key:k", "new")
	assertAbsent(t, b, "s3key:dead")
	if cursor, _ := readCursor(b.db, "a"); cursor.Seq != 2 {
		t.Fatalf("cursor %d, want 2: an entry that loses still advances the cursor", cursor.Seq)
	}

	pullAll(t, b, a)
	assertValue(t, a, "s3key:k", "new")
	assertAbsent(t, a, "s3key:dead")

	clock.advance(time.Second)
	mustPut(t, a, "s3key:dead", "back")
	pullAll(t, a, b)
	assertValue(t, b, "s3key:dead", "back")
}

func TestLocalWriteAfterApplyWinsDespiteClockSkew(t *testing.T) {
	clock := newManualClock()
	ahead := newManualClock()
	ahead.advance(20 * time.Second)

	a := openTestLog(t, "a", ahead)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:k", "from-a")
	pullAll(t, a, b)
	mustPut(t, b, "s3key:k", "from-b")
	pullAll(t, b, a)

	assertValue(t, a, "s3key:k", "from-b")
	assertValue(t, b, "s3key:k", "from-b")
}

func TestPeerEntriesOutsideReplicatedPrefixesAreRejected(t *testing.T) {
	l := openTestLog(t, "a", newManualClock())

	entry := &rpc.ReplicationEntry{Seq: 1, Clock: 1, Origin: "b", Epoch: 1, Records: []*rpc.ReplicatedRecord{{Key: []byte("rstate:epoch"), Value: []byte("x")}}}
	if _, err := l.applyEntries(&rpc.ReplicationCursor{NodeId: "b", Epoch: 1, Seq: 1}, []*rpc.ReplicationEntry{entry}); err == nil {
		t.Fatal("an entry writing a local key was applied")
	}
}

func TestDeleteRangeOverReplicatedKeysIsRefused(t *testing.T) {
	l := openTestLog(t, "a", newManualClock())

	if err := l.db.DeleteRange([]byte("s3key:"), []byte("s3key;")); err == nil {
		t.Fatal("a range delete of S3 keys bypassed the replication log")
	}
	if err := l.db.DeleteRange([]byte("evq:r:"), []byte("evq:r;")); err != nil {
		t.Fatalf("range delete of local keys: %v", err)
	}
}

func TestTruncateKeepsWhatAMemberLacks(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)
	c := openTestLog(t, "c", clock)
	members := []NodeID{"a", "b", "c"}

	for _, key := range []string{"s3key:1", "s3key:2", "s3key:3"} {
		mustPut(t, a, key, "v")
	}
	pullAll(t, a, c)
	pullAll(t, a, c)
	mustPut(t, a, "s3key:4", "v")
	pullAll(t, a, b)
	pullAll(t, a, b)

	if err := a.truncate(clock.Now(), time.Hour, members); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if a.floor != 3 {
		t.Fatalf("floor %d, want 3: c has pulled only the first three entries", a.floor)
	}
	if n := countPrefix(t, a.db, logEntryPrefix); n != 1 {
		t.Fatalf("%d entries kept, want 1", n)
	}
	if pullAll(t, a, c) {
		t.Fatal("c resynced although the log still holds what it lacks")
	}
	assertValue(t, c, "s3key:4", "v")
}

func TestTruncatePastTheAgeCapForcesAResync(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:1", "v")
	mustDelete(t, a, "s3key:1")
	clock.advance(2 * time.Hour)
	mustPut(t, a, "s3key:2", "v")

	if err := a.truncate(clock.Now(), time.Hour, []NodeID{"a", "b"}); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if a.floor != 2 {
		t.Fatalf("floor %d, want 2 past the expired entries", a.floor)
	}
	if !pullAll(t, a, b) {
		t.Fatal("b resumed from a log that lost the entries it lacks")
	}

	resyncAll(t, a, b)
	assertValue(t, b, "s3key:2", "v")
	assertAbsent(t, b, "s3key:1")
	if pullAll(t, a, b) {
		t.Fatal("b still needs a resync after adopting a's cursor")
	}
}

func TestSequenceSurvivesTruncationAndRestart(t *testing.T) {
	clock := newManualClock()
	db := openTestDB(t)
	a := attachTestLog(t, db, "a", clock)

	mustPut(t, a, "s3key:1", "v")
	mustPut(t, a, "s3key:2", "v")
	if err := a.truncate(clock.Now(), time.Hour, []NodeID{"a"}); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	if n := countPrefix(t, db, logEntryPrefix); n != 0 {
		t.Fatalf("%d entries left after a full truncation", n)
	}

	clock.advance(-time.Hour)
	if err := a.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened := attachTestLog(t, db, "a", clock)
	if reopened.epoch != a.epoch {
		t.Fatalf("epoch changed across a restart: %d then %d", a.epoch, reopened.epoch)
	}
	mustPut(t, reopened, "s3key:3", "v")
	if got := reopened.readableSeq(); got != 3 {
		t.Fatalf("sequence %d after restart, want 3", got)
	}

	before, err := readRecordState(db, []byte("s3key:1"))
	if err != nil || before == nil {
		t.Fatalf("state of s3key:1 = %v (%v)", before, err)
	}
	mustDelete(t, reopened, "s3key:1")
	after, err := readRecordState(db, []byte("s3key:1"))
	if err != nil || after == nil || after.Clock <= before.Clock {
		t.Fatalf("deletion after a restart with the wall clock behind got ballot %v, want past %d", after, before.Clock)
	}
}

func TestResyncDeletesWhatThePeerDeleted(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	c := openTestLog(t, "c", clock)

	mustPut(t, a, "s3key:revoked", "v")
	mustPut(t, a, "iamuser:gone", "v")
	mustPut(t, a, "s3key:kept", "v")
	pullAll(t, a, c)

	mustPut(t, c, "s3key:only-on-c", "v")
	if err := c.db.PutSilent([]byte("bucket:legacy"), []byte("v")); err != nil {
		t.Fatalf("put legacy record: %v", err)
	}

	mustDelete(t, a, "s3key:revoked")
	mustDelete(t, a, "iamuser:gone")
	clock.advance(30 * 24 * time.Hour)

	resyncAll(t, a, c)
	assertAbsent(t, c, "s3key:revoked")
	assertAbsent(t, c, "iamuser:gone")
	assertValue(t, c, "s3key:kept", "v")
	assertValue(t, c, "s3key:only-on-c", "v")
	assertValue(t, c, "bucket:legacy", "v")

	resyncAll(t, c, a)
	assertValue(t, a, "s3key:only-on-c", "v")
	assertValue(t, a, "bucket:legacy", "v")
	assertAbsent(t, a, "s3key:revoked")
}

func TestResyncAppliesTombstonesAndNewerRecords(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, b, "s3key:k", "stale")
	mustPut(t, b, "s3key:d", "stale")
	clock.advance(time.Second)
	mustPut(t, a, "s3key:k", "fresh")
	mustPut(t, a, "s3key:d", "x")
	mustDelete(t, a, "s3key:d")

	result := resyncAll(t, a, b)
	if result.records != 2 {
		t.Fatalf("snapshot streamed %d records, want 2", result.records)
	}
	assertValue(t, b, "s3key:k", "fresh")
	assertAbsent(t, b, "s3key:d")

	cursor, err := readCursor(b.db, "a")
	if err != nil || cursor.Seq != 3 {
		t.Fatalf("cursor after resync = %v (%v), want a's sequence 3", cursor, err)
	}
}

func TestConcurrentWritesToOneKeyConverge(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)

	const writers = 16
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			if err := a.db.Put([]byte("s3key:k"), []byte(strconv.Itoa(i))); err != nil {
				t.Errorf("put: %v", err)
			}
		})
	}
	wg.Wait()

	pullAll(t, a, b)
	local, _ := valueOf(t, a.db, "s3key:k")
	assertValue(t, b, "s3key:k", local)
}
