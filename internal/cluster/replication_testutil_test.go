package cluster

import (
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func newManualClock() *manualClock {
	return &manualClock{now: time.UnixMilli(1_800_000_000_000)}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func openTestDB(t *testing.T) *database.PebbleDB {
	t.Helper()
	db, err := database.NewPebbleDBWithSync(t.TempDir(), false)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func openTestLog(t *testing.T, node NodeID, clock *manualClock) *replicationLog {
	t.Helper()
	return attachTestLog(t, openTestDB(t), node, clock)
}

func attachTestLog(t *testing.T, db *database.PebbleDB, node NodeID, clock *manualClock) *replicationLog {
	t.Helper()
	l, err := openReplicationLog(db, node, clock.Now)
	if err != nil {
		t.Fatalf("open replication log of %s: %v", node, err)
	}
	db.SetHook(l)
	t.Cleanup(db.ClearHook)
	return l
}

func pullAll(t *testing.T, from, to *replicationLog) bool {
	t.Helper()
	for {
		cursor, err := readCursor(to.db, from.self)
		if err != nil {
			t.Fatalf("read cursor: %v", err)
		}
		batch, err := from.pull(&rpc.ReplicationLogRequest{NodeId: string(to.self), Epoch: cursor.Epoch, AfterSeq: cursor.Seq})
		if err != nil {
			t.Fatalf("pull %s: %v", from.self, err)
		}
		outcome, err := to.applyPulled(from.self, cursor, batch)
		if err != nil {
			t.Fatalf("apply pull of %s on %s: %v", from.self, to.self, err)
		}
		if outcome.resync {
			return true
		}
		if outcome.caughtUp {
			return false
		}
	}
}

func resyncAll(t *testing.T, from, to *replicationLog) snapshotResult {
	t.Helper()

	var chunks []*rpc.ReplicationSnapshotChunk
	if err := from.snapshot(func(c *rpc.ReplicationSnapshotChunk) error {
		chunks = append(chunks, c)
		return nil
	}); err != nil {
		t.Fatalf("snapshot of %s: %v", from.self, err)
	}

	recv := func() (*rpc.ReplicationSnapshotChunk, error) {
		if len(chunks) == 0 {
			return nil, io.EOF
		}
		c := chunks[0]
		chunks = chunks[1:]
		return c, nil
	}
	result, err := to.reconcileSnapshot(recv)
	if err != nil {
		t.Fatalf("resync %s from %s: %v", to.self, from.self, err)
	}
	return result
}

func mustPut(t *testing.T, l *replicationLog, key, value string) {
	t.Helper()
	if err := l.db.Put([]byte(key), []byte(value)); err != nil {
		t.Fatalf("put %s on %s: %v", key, l.self, err)
	}
}

func mustDelete(t *testing.T, l *replicationLog, key string) {
	t.Helper()
	if err := l.db.Delete([]byte(key)); err != nil {
		t.Fatalf("delete %s on %s: %v", key, l.self, err)
	}
}

func valueOf(t *testing.T, db *database.PebbleDB, key string) (string, bool) {
	t.Helper()
	data, err := db.Get([]byte(key))
	if errors.Is(err, pebble.ErrNotFound) {
		return "", false
	}
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	return string(data), true
}

func assertValue(t *testing.T, l *replicationLog, key, want string) {
	t.Helper()
	got, found := valueOf(t, l.db, key)
	if !found {
		t.Fatalf("%s on %s is missing, want %q", key, l.self, want)
	}
	if got != want {
		t.Fatalf("%s on %s = %q, want %q", key, l.self, got, want)
	}
}

func assertAbsent(t *testing.T, l *replicationLog, key string) {
	t.Helper()
	if got, found := valueOf(t, l.db, key); found {
		t.Fatalf("%s on %s = %q, want it deleted", key, l.self, got)
	}
}

func countPrefix(t *testing.T, db *database.PebbleDB, prefix string) int {
	t.Helper()
	it, err := db.NewIteratorWithPrefix([]byte(prefix))
	if err != nil {
		t.Fatalf("iterate %s: %v", prefix, err)
	}
	defer it.Close()

	count := 0
	for it.First(); it.Valid(); it.Next() {
		count++
	}
	return count
}
