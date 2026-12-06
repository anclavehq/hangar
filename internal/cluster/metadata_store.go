package cluster

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cockroachdb/pebble"
	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	metadataRPCWait       = 5 * time.Second
	metadataWriteAttempts = 3
)

// ClusteredMetadataStore keeps each object's metadata on enough nodes to survive as many losses
// as its data: f = max(1, m) with erasure coding m, on min(N, 2f + 1) nodes. A write returns once
// f + 1 copies stored it, and a read asks enough copies to meet every write quorum, returns the
// one with the newest ballot, and brings the older copies up to date.
type ClusteredMetadataStore struct {
	rt      *Runtime
	cl      *Cluster
	pool    *ConnPool
	replica *metadataReplica
}

func NewClusteredMetadataStore(rt *Runtime) *ClusteredMetadataStore {
	return &ClusteredMetadataStore{rt: rt, cl: rt.Cluster, pool: rt.Pool, replica: rt.metadata}
}

func (s *ClusteredMetadataStore) owners(bucket, key string) []NodeID {
	owners := s.cl.ObjectShardReplicas(bucket, key, 2*s.faultTolerance()+1)
	if len(owners) == 0 {
		return []NodeID{s.cl.Self()}
	}
	return owners
}

func (s *ClusteredMetadataStore) owns(bucket, key string) bool {
	return slices.Contains(s.owners(bucket, key), s.cl.Self())
}

// reachable skips an owner the heartbeats mark down, so a request does not wait out its timeout.
func (s *ClusteredMetadataStore) reachable(id NodeID) bool {
	return s.cl.NodeStatus(id) == StatusActive
}

func (s *ClusteredMetadataStore) faultTolerance() int {
	return s.cl.Geometry().metadataFaultTolerance()
}

func metadataWriteQuorum(copies, tolerance int) int {
	return min(tolerance+1, copies)
}

func metadataReadQuorum(copies, tolerance int) int {
	return copies - metadataWriteQuorum(copies, tolerance) + 1
}

func (s *ClusteredMetadataStore) PutRaw(bucket, key string, raw []byte) error {
	return s.write(&rpc.MetadataRecord{Bucket: bucket, Key: key, Metadata: raw})
}

func (s *ClusteredMetadataStore) DeleteRaw(bucket, key string) ([]byte, error) {
	previous, err := s.GetRaw(bucket, key)
	if err != nil {
		return nil, err
	}
	if err := s.write(&rpc.MetadataRecord{Bucket: bucket, Key: key, Tombstone: true}); err != nil {
		return nil, err
	}
	return previous, nil
}

// write stores record on a quorum of its owners. An owner holding a copy written with a later
// clock refuses it and returns that clock; the writer then moves its own clock past it and writes
// again, so a write never loses to an earlier one because its node's clock lags.
func (s *ClusteredMetadataStore) write(record *rpc.MetadataRecord) error {
	record.Origin = string(s.cl.Self())
	lease, err := s.replica.leases.heldLeaseFor(record.Bucket, record.Key)
	if err != nil {
		return err
	}
	record.Lease = lease
	previous, counted := s.previousUnderLease(record)
	owners := s.owners(record.Bucket, record.Key)
	required := metadataWriteQuorum(len(owners), s.faultTolerance())

	for range metadataWriteAttempts {
		record.Clock = s.replica.clock.next()

		var newer uint64
		newer, err = s.writeQuorum(owners, required, record)
		if newer == 0 {
			switch {
			case err != nil:
				s.replica.leases.forgetCurrent(record.Bucket, record.Key)
			case counted:
				s.recordUsageChange(record.Bucket, previous, record.Metadata)
				s.replica.leases.rememberCurrent(record.Bucket, record.Key, record.Metadata)
			}
			return err
		}
		s.replica.clock.observe(newer)
	}
	return fmt.Errorf("metadata %s/%s: owners kept refusing it for a later copy: %w", record.Bucket, record.Key, err)
}

// previousUnderLease returns the record a write under the key's lease replaces, from the last read
// under that lease or from a read now. A write outside a lease counts no usage change: it moves
// copies, or removes a whole bucket whose usage goes with it.
func (s *ClusteredMetadataStore) previousUnderLease(record *rpc.MetadataRecord) ([]byte, bool) {
	if record.Lease == "" || s.ledger() == nil {
		return nil, false
	}
	if previous, known := s.replica.leases.currentUnderLease(record.Bucket, record.Key); known {
		return previous, true
	}
	previous, err := s.GetRaw(record.Bucket, record.Key)
	switch {
	case err == nil:
		return previous, true
	case errors.Is(err, pebble.ErrNotFound):
		return nil, true
	}
	log.Warn().Err(err).Str("bucket", record.Bucket).Str("key", record.Key).Msg("Could not read the record a write replaces; the next usage reconciliation counts the change.")
	return nil, false
}

type metadataWriteResult struct {
	newer uint64
	err   error
}

func (s *ClusteredMetadataStore) writeQuorum(owners []NodeID, required int, record *rpc.MetadataRecord) (uint64, error) {
	results := make(chan metadataWriteResult, len(owners))
	for _, id := range owners {
		go func() {
			newer, err := s.writeTo(id, record)
			results <- metadataWriteResult{newer: newer, err: err}
		}()
	}

	stored := 0
	var newest uint64
	var errs []error
	for answered := 1; answered <= len(owners); answered++ {
		result := <-results
		switch {
		case result.err != nil:
			errs = append(errs, result.err)
		case result.newer != 0:
			newest = max(newest, result.newer)
		default:
			stored++
		}
		if stored >= required {
			return 0, nil
		}
		if answered-stored > len(owners)-required {
			break
		}
	}

	err := errors.Join(fmt.Errorf("metadata %s/%s: %w: %d copies stored, %d required", record.Bucket, record.Key, storage.ErrDrivesUnavailable, stored, required), errors.Join(errs...))
	return newest, err
}

func (s *ClusteredMetadataStore) putMetadataOn(ctx context.Context, id NodeID, record *rpc.MetadataRecord) (*rpc.MetadataAck, error) {
	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", id, err)
	}
	ack, err := cli.PutMetadata(ctx, record)
	if err != nil {
		return nil, fmt.Errorf("put metadata on %s: %w", id, err)
	}
	return ack, nil
}

func (s *ClusteredMetadataStore) writeTo(id NodeID, record *rpc.MetadataRecord) (uint64, error) {
	if id == s.cl.Self() {
		_, newer, err := s.replica.apply(record)
		return newer, err
	}
	if !s.reachable(id) {
		return 0, fmt.Errorf("%s: %w", id, ErrPeerUnavailable)
	}

	ctx, cancel := context.WithTimeout(context.Background(), metadataRPCWait)
	defer cancel()

	ack, err := s.putMetadataOn(ctx, id, record)
	if lostConnection(ctx, err) {
		ack, err = s.putMetadataOn(ctx, id, record)
	}
	if err != nil {
		return 0, err
	}
	if ack.NewerClock != 0 {
		return ack.NewerClock, nil
	}
	if !ack.Ok {
		return 0, fmt.Errorf("put metadata on %s: %s", id, ack.Error)
	}
	return 0, nil
}

type metadataAnswer struct {
	owner  NodeID
	record *rpc.MetadataRecord
	err    error
}

// GetRaw asks the fewest copies a read needs, this node first, and asks another one for each that
// fails, so a healthy read costs one round trip per remote copy it needs.
func (s *ClusteredMetadataStore) GetRaw(bucket, key string) ([]byte, error) {
	owners := s.owners(bucket, key)
	targets, required := s.readTargets(owners)
	targets = selfFirst(targets, s.cl.Self())

	answers := make(chan metadataAnswer, len(targets))
	launched := 0
	ask := func() {
		id := targets[launched]
		launched++
		go func() {
			record, err := s.readFrom(id, bucket, key)
			answers <- metadataAnswer{owner: id, record: record, err: err}
		}()
	}
	for launched < min(required, len(targets)) {
		ask()
	}

	var received []metadataAnswer
	var errs []error
	for pending := launched; pending > 0 && len(received) < required; pending-- {
		answer := <-answers
		if answer.err == nil {
			received = append(received, answer)
			continue
		}
		errs = append(errs, answer.err)
		if launched < len(targets) {
			ask()
			pending++
		}
	}
	if len(received) < required {
		return nil, errors.Join(fmt.Errorf("metadata %s/%s: %w: %d copies answered, %d required", bucket, key, storage.ErrDrivesUnavailable, len(received), required), errors.Join(errs...))
	}

	newest := newestMetadata(received)
	s.repair(newest, received, owners)

	if newest == nil || !newest.Found || newest.Tombstone {
		s.replica.leases.rememberCurrent(bucket, key, nil)
		return nil, pebble.ErrNotFound
	}
	s.replica.leases.rememberCurrent(bucket, key, newest.Metadata)
	return newest.Metadata, nil
}

func selfFirst(ids []NodeID, self NodeID) []NodeID {
	i := slices.Index(ids, self)
	if i <= 0 {
		return ids
	}
	out := append([]NodeID{self}, ids[:i]...)
	return append(out, ids[i+1:]...)
}

// readTargets returns the nodes a read asks and how many must answer. While a member has not yet
// handed its copies to the owners of the current layout, a record may still live only on nodes
// that owned it before: the read then asks every member, and enough of them to meet any quorum a
// write reached under any layout.
func (s *ClusteredMetadataStore) readTargets(owners []NodeID) ([]NodeID, int) {
	if s.cl.MetadataHandoffPending() {
		if members := s.cl.memberIDs(); len(members) > 0 {
			return members, max(1, len(members)-s.cl.handoffFaultTolerance())
		}
	}
	return owners, metadataReadQuorum(len(owners), s.faultTolerance())
}

func newestMetadata(answers []metadataAnswer) *rpc.MetadataRecord {
	var newest *rpc.MetadataRecord
	for _, answer := range answers {
		if !answer.record.Found {
			continue
		}
		if newest == nil || recordBallot(answer.record).newerThan(recordBallot(newest)) {
			newest = answer.record
		}
	}
	return newest
}

// repair sends the newest copy to the owners that answered with an older one. A copy written
// before versions existed has no ballot to order it by and is left as it is.
func (s *ClusteredMetadataStore) repair(newest *rpc.MetadataRecord, answers []metadataAnswer, owners []NodeID) {
	if newest == nil || newest.Clock == 0 {
		return
	}
	for _, answer := range answers {
		if !slices.Contains(owners, answer.owner) || !recordBallot(newest).newerThan(recordBallot(answer.record)) {
			continue
		}
		go func() {
			if _, err := s.writeTo(answer.owner, newest); err != nil {
				log.Debug().Err(err).Str("owner", string(answer.owner)).Msg("Metadata read repair failed.")
			}
		}()
	}
}

func (s *ClusteredMetadataStore) readFrom(id NodeID, bucket, key string) (*rpc.MetadataRecord, error) {
	if id == s.cl.Self() {
		if err := s.replica.serving(); err != nil {
			return nil, err
		}
		return s.replica.read(bucket, key)
	}
	if !s.reachable(id) {
		return nil, fmt.Errorf("%s: %w", id, ErrPeerUnavailable)
	}

	ctx, cancel := context.WithTimeout(context.Background(), metadataRPCWait)
	defer cancel()

	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", id, err)
	}
	record, err := cli.GetMetadata(ctx, &rpc.MetadataKey{Bucket: bucket, Key: key})
	if err != nil {
		return nil, fmt.Errorf("get metadata from %s: %w", id, err)
	}
	return record, nil
}
