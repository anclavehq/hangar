package cluster

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/database"
)

func reopenCheckpoint(t *testing.T, path string) *database.PebbleDB {
	t.Helper()
	db, err := database.NewPebbleDBWithSync(path, false)
	if err != nil {
		t.Fatalf("open checkpoint: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func checkpoint(t *testing.T, db *database.PebbleDB) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "checkpoint")
	if err := db.Checkpoint(path); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	return path
}

func TestLocalDeleteAfterRestartOutranksAPulledWriteFromAClockAhead(t *testing.T) {
	clock := newManualClock()
	ahead := newManualClock()
	ahead.advance(20 * time.Second)

	db := openTestDB(t)
	a := attachTestLog(t, db, "a", clock)
	b := openTestLog(t, "b", ahead)

	mustPut(t, b, "s3key:k", "secret")
	pullAll(t, b, a)
	assertValue(t, a, "s3key:k", "secret")

	db.ClearHook()
	restarted := attachTestLog(t, db, "a", clock)
	mustDelete(t, restarted, "s3key:k")
	pullAll(t, restarted, b)
	assertAbsent(t, b, "s3key:k")
}

func TestRestoredStoreStartsANewEpoch(t *testing.T) {
	clock := newManualClock()
	db := openTestDB(t)
	a := attachTestLog(t, db, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:k", "v")
	backup := checkpoint(t, db)
	mustPut(t, a, "s3key:x", "v")
	mustPut(t, a, "s3key:y", "v")
	pullAll(t, a, b)

	if err := ForgetReplicationEpoch(backup, ""); err != nil {
		t.Fatalf("forget replication epoch: %v", err)
	}
	clock.advance(time.Minute)
	restored := attachTestLog(t, reopenCheckpoint(t, backup), "a", clock)
	if restored.epoch == a.epoch {
		t.Fatal("the restored store kept the epoch whose sequences peers already pulled")
	}

	mustDelete(t, restored, "s3key:k")
	mustPut(t, restored, "s3key:z1", "v")
	mustPut(t, restored, "s3key:z2", "v")
	if !pullAll(t, restored, b) {
		t.Fatal("b resumed from the restored log instead of resynchronising")
	}
	resyncAll(t, restored, b)
	assertAbsent(t, b, "s3key:k")
	assertValue(t, b, "s3key:z2", "v")
	if pullAll(t, restored, b) {
		t.Fatal("b still needs a resync after adopting the new epoch")
	}
}

func TestPullPastTheLastSequenceStartsANewEpoch(t *testing.T) {
	clock := newManualClock()
	db := openTestDB(t)
	a := attachTestLog(t, db, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "s3key:k", "v")
	if err := a.db.PutSilent([]byte(cleanShutdownKey), []byte{}); err != nil {
		t.Fatalf("mark a clean shutdown: %v", err)
	}
	stoppedSnapshot := checkpoint(t, db)
	mustPut(t, a, "s3key:x", "v")
	mustPut(t, a, "s3key:y", "v")
	pullAll(t, a, b)

	rolledBack := attachTestLog(t, reopenCheckpoint(t, stoppedSnapshot), "a", clock)
	if rolledBack.epoch != a.epoch {
		t.Fatal("a store closed cleanly is expected to keep its epoch")
	}
	if !pullAll(t, rolledBack, b) {
		t.Fatal("b resumed past the sequences the origin lost")
	}
	if rolledBack.epoch == a.epoch {
		t.Fatal("the origin kept an epoch whose sequences it will reissue")
	}

	mustDelete(t, rolledBack, "s3key:k")
	resyncAll(t, rolledBack, b)
	assertAbsent(t, b, "s3key:k")
}

func TestARevocationOutlastsAnyDelay(t *testing.T) {
	clock := newManualClock()
	x := openTestLog(t, "x", clock)
	y := openTestLog(t, "y", clock)
	z := openTestLog(t, "z", clock)

	mustPut(t, x, "s3key:k", "original")
	pullAll(t, x, y)
	pullAll(t, x, z)

	clock.advance(time.Second)
	mustPut(t, z, "s3key:k", "updated-while-isolated")

	clock.advance(time.Second)
	mustDelete(t, y, "s3key:k")
	pullAll(t, y, x)

	clock.advance(5 * 365 * 24 * time.Hour)
	resyncAll(t, x, y)
	pullAll(t, z, y)
	resyncAll(t, z, y)
	assertAbsent(t, y, "s3key:k")

	pullAll(t, y, z)
	assertAbsent(t, z, "s3key:k")
}

func TestPerObjectDeletionReachesANodeThatMissedIt(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)
	c := openTestLog(t, "c", clock)

	mustPut(t, a, "mpu:bucket/key/upload", "open")
	pullAll(t, a, b)
	pullAll(t, a, c)

	clock.advance(time.Second)
	mustDelete(t, a, "mpu:bucket/key/upload")
	pullAll(t, a, b)

	resyncAll(t, c, b)
	assertAbsent(t, b, "mpu:bucket/key/upload")

	resyncAll(t, b, c)
	assertAbsent(t, c, "mpu:bucket/key/upload")
}

func TestRestoredStoreDropsPerObjectRecordsTheSnapshotLacks(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)

	mustPut(t, a, "mpu:bucket/key/kept", "open")
	mustPut(t, a, "version:bucket/key/1", "v")
	pullAll(t, a, b)
	mustPut(t, b, "mpu:bucket/key/completed-since", "open")
	mustPut(t, b, "mpupart:completed-since/1", "part")
	mustPut(t, b, "version:bucket/key/0", "deleted-since")
	mustPut(t, b, "s3key:k", "kept")

	if err := b.startEpoch(); err != nil {
		t.Fatalf("new epoch: %v", err)
	}
	b.restoring.Store(true)
	mustPut(t, b, "mpu:bucket/key/started-after-restore", "open")
	resyncAll(t, a, b)

	assertValue(t, b, "mpu:bucket/key/started-after-restore", "open")
	assertValue(t, b, "mpu:bucket/key/kept", "open")
	assertValue(t, b, "version:bucket/key/1", "v")
	assertValue(t, b, "s3key:k", "kept")
	for _, key := range []string{"mpu:bucket/key/completed-since", "mpupart:completed-since/1", "version:bucket/key/0"} {
		assertAbsent(t, b, key)
		if state, err := readRecordState(b.db, []byte(key)); err != nil || state != nil {
			t.Fatalf("state of %s = %v, %v; want none", key, state, err)
		}
	}
}

func TestAPullBehindTheRetentionResynchronises(t *testing.T) {
	clock := newManualClock()
	a := openTestLog(t, "a", clock)
	b := openTestLog(t, "b", clock)
	b.retention = time.Hour

	mustPut(t, a, "mpu:bucket/key/upload", "open")
	clock.advance(2 * time.Hour)
	if !pullAll(t, a, b) {
		t.Fatal("entries older than the retention were replayed instead of asking for a resync")
	}
	assertAbsent(t, b, "mpu:bucket/key/upload")
}

func TestWritesAfterCloseAreRefusedInsteadOfLeavingTheLog(t *testing.T) {
	a := openTestLog(t, "a", newManualClock())

	if err := a.close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, _, err := a.Augment([]database.BatchOp{{Key: []byte("s3key:k"), Delete: true}}); !errors.Is(err, errReplicationClosed) {
		t.Fatalf("augment after close: %v, want %v", err, errReplicationClosed)
	}
	if _, finish, err := a.Augment([]database.BatchOp{{Key: []byte("usage:b"), Value: []byte("1")}}); err != nil || finish != nil {
		t.Fatalf("a key outside the replicated prefixes must still be written (%v)", err)
	}
}
