package cluster

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const (
	keyLeaseTTL = 10 * time.Second

	// keyLeaseWriterMemory keeps the last writer of a key after its lease ends, for the next
	// holder to wait until the settings that writer changed reach it.
	keyLeaseWriterMemory = time.Minute
	keyLeaseSweepEvery   = time.Second

	keyLeasesUntilKey = "rstate:key-leases-until"
)

var errKeyLeaseLost = errors.New("the write holds no live lease on this owner")

type keyLeaseEntry struct {
	lease      string
	expires    time.Time
	lastWriter *rpc.ReplicationCursor
	forgetAt   time.Time
}

// keyLeases is the lease table of the keys this node owns. A key has at most one live lease, and
// a write carrying a lease applies only while that lease is live here, so a holder whose lease
// ran out, after a long pause for instance, can no longer change the record.
type keyLeases struct {
	now func() time.Time

	mu          sync.Mutex
	grantsFrom  time.Time
	persisted   time.Time
	entries     map[string]*keyLeaseEntry
	lastSweep   time.Time
	persistTo   func(until time.Time) error
	heldByLocal map[string]*heldLease
	layout      func() uint64
	closed      bool
}

type heldLease struct {
	id       string
	acquired time.Time

	// current is the record as this node last read or wrote it under the lease, to count the
	// usage change of the next write.
	current      []byte
	currentKnown bool
}

func newKeyLeases(now func() time.Time) *keyLeases {
	return &keyLeases{now: now, entries: map[string]*keyLeaseEntry{}, heldByLocal: map[string]*heldLease{}}
}

func keyLeaseName(bucket, key string) string {
	return bucket + "\x00" + key
}

// load refuses grants until the leases the previous run may have granted have expired: their
// holders may still be writing, and this run does not know them.
func (k *keyLeases) load(db *database.PebbleDB) error {
	until, _, err := readUint64(db, keyLeasesUntilKey)
	if err != nil {
		return err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.grantsFrom = time.UnixMilli(int64(until))
	k.persisted = k.grantsFrom
	k.persistTo = func(until time.Time) error {
		return db.PutSilent([]byte(keyLeasesUntilKey), uint64Value(uint64(until.UnixMilli())))
	}
	return nil
}

func (k *keyLeases) grant(req *rpc.KeyLease) (*rpc.KeyLeaseGrant, error) {
	now := k.now()
	ttl := min(time.Duration(req.TtlMs)*time.Millisecond, keyLeaseTTL)
	if ttl <= 0 {
		ttl = keyLeaseTTL
	}

	if k.layout != nil && req.LayoutVersion < k.layout() {
		return &rpc.KeyLeaseGrant{}, nil
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed || now.Before(k.grantsFrom) {
		return &rpc.KeyLeaseGrant{}, nil
	}
	k.sweep(now)

	name := keyLeaseName(req.Bucket, req.Key)
	entry := k.entries[name]
	if entry != nil && entry.lease != "" && entry.lease != req.Lease && now.Before(entry.expires) {
		return &rpc.KeyLeaseGrant{}, nil
	}

	expires := now.Add(ttl)
	if err := k.persistUntil(expires); err != nil {
		return nil, err
	}
	if entry == nil {
		entry = &keyLeaseEntry{}
		k.entries[name] = entry
	}
	entry.lease, entry.expires = req.Lease, expires
	entry.forgetAt = expires.Add(keyLeaseWriterMemory)
	return &rpc.KeyLeaseGrant{Granted: true, LastWriter: entry.lastWriter}, nil
}

// persistUntil records how long the granted leases may live, a lease length ahead so most grants
// write nothing.
func (k *keyLeases) persistUntil(expires time.Time) error {
	if k.persistTo == nil || !expires.After(k.persisted) {
		return nil
	}
	until := expires.Add(keyLeaseTTL)
	if err := k.persistTo(until); err != nil {
		return fmt.Errorf("record the key lease horizon: %w", err)
	}
	k.persisted = until
	return nil
}

// close stops granting and records when the last lease granted here ends, so the next start waits
// only that long: after a clean shutdown with no live lease, it grants at once.
func (k *keyLeases) close() error {
	now := k.now()

	k.mu.Lock()
	defer k.mu.Unlock()
	k.closed = true
	if k.persistTo == nil {
		return nil
	}

	until := now
	for _, entry := range k.entries {
		if entry.lease != "" && entry.expires.After(until) {
			until = entry.expires
		}
	}
	if err := k.persistTo(until); err != nil {
		return fmt.Errorf("record the end of the granted key leases: %w", err)
	}
	k.persisted = until
	return nil
}

func (k *keyLeases) release(req *rpc.KeyLease) {
	now := k.now()

	k.mu.Lock()
	defer k.mu.Unlock()
	entry := k.entries[keyLeaseName(req.Bucket, req.Key)]
	if entry == nil || entry.lease != req.Lease {
		return
	}
	entry.lease, entry.expires = "", time.Time{}
	if req.LastWriter != nil {
		entry.lastWriter = req.LastWriter
	}
	entry.forgetAt = now.Add(keyLeaseWriterMemory)
}

func (k *keyLeases) live(bucket, key, lease string) bool {
	now := k.now()

	k.mu.Lock()
	defer k.mu.Unlock()
	entry := k.entries[keyLeaseName(bucket, key)]
	return entry != nil && entry.lease == lease && now.Before(entry.expires)
}

func (k *keyLeases) sweep(now time.Time) {
	if now.Sub(k.lastSweep) < keyLeaseSweepEvery {
		return
	}
	k.lastSweep = now
	for name, entry := range k.entries {
		if now.After(entry.forgetAt) {
			delete(k.entries, name)
		}
	}
}

func (k *keyLeases) hold(bucket, key, id string, acquired time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.heldByLocal[keyLeaseName(bucket, key)] = &heldLease{id: id, acquired: acquired}
}

func (k *keyLeases) drop(bucket, key, id string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	name := keyLeaseName(bucket, key)
	if held := k.heldByLocal[name]; held != nil && held.id == id {
		delete(k.heldByLocal, name)
	}
}

// rememberCurrent records the value of bucket/key read or written under the lease this node holds.
func (k *keyLeases) rememberCurrent(bucket, key string, value []byte) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if held := k.heldByLocal[keyLeaseName(bucket, key)]; held != nil {
		held.current, held.currentKnown = value, true
	}
}

func (k *keyLeases) forgetCurrent(bucket, key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if held := k.heldByLocal[keyLeaseName(bucket, key)]; held != nil {
		held.current, held.currentKnown = nil, false
	}
}

func (k *keyLeases) currentUnderLease(bucket, key string) ([]byte, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	held := k.heldByLocal[keyLeaseName(bucket, key)]
	if held == nil {
		return nil, false
	}
	return held.current, held.currentKnown
}

// heldLeaseFor returns the lease this node holds on bucket/key, for the writes it makes under it.
// A lease past half its length is no longer used: the owners may drop it before the write lands.
func (k *keyLeases) heldLeaseFor(bucket, key string) (string, error) {
	k.mu.Lock()
	held := k.heldByLocal[keyLeaseName(bucket, key)]
	k.mu.Unlock()
	if held == nil {
		return "", nil
	}
	if k.now().Sub(held.acquired) > keyLeaseTTL/2 {
		return "", fmt.Errorf("metadata %s/%s: %w", bucket, key, errKeyLeaseExpired)
	}
	return held.id, nil
}

var errKeyLeaseExpired = errors.New("the lease on the key ran out before the write")
