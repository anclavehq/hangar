package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"slices"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	keyLeaseAcquireWait = 10 * time.Second
	keyLeaseRetryMin    = 2 * time.Millisecond
	keyLeaseRetryMax    = 10 * time.Millisecond

	// keyLeaseJointLayouts bounds how many earlier layouts a lease must also hold a majority of
	// while members still hand off their metadata.
	keyLeaseJointLayouts = 8

	settingsCatchUpWait = 5 * time.Second
	settingsCatchUpPoll = 10 * time.Millisecond
)

var (
	errKeyLeaseContended = errors.New("another node holds the lease on the key")
	errSettingsBehind    = errors.New("the settings the last writer of the key changed have not reached this node")
)

// LockKey takes the cluster-wide lease on bucket/key, which serialises the writes of every node
// to it the way a local lock does on a single node. The lease needs a majority of the key's owners,
// and of its owners in each layout some member has not handed off yet, so two nodes holding
// different layouts cannot both get it. Before it returns, the settings the previous holder
// changed, such as object version records, have reached this node.
func (s *ClusteredMetadataStore) LockKey(bucket, key string) (func(), error) {
	id, err := newKeyLeaseID()
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(keyLeaseAcquireWait)
	backoff := keyLeaseRetryMin
	for {
		acquired := s.replica.leases.now()
		writers, err := s.acquireKeyLease(bucket, key, id)
		if err == nil {
			s.replica.leases.hold(bucket, key, id, acquired)
			if err := s.awaitSettingsFrom(writers); err != nil {
				s.unlockKey(bucket, key, id)
				return nil, fmt.Errorf("lock %s/%s: %w: %w", bucket, key, storage.ErrDrivesUnavailable, err)
			}
			return func() { s.unlockKey(bucket, key, id) }, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("lock %s/%s: %w: %w", bucket, key, storage.ErrDrivesUnavailable, err)
		}
		time.Sleep(backoff/2 + mathrand.N(backoff/2+1)) //nolint:gosec // retry jitter only spreads contending nodes; nothing depends on it being unpredictable
		backoff = min(2*backoff, keyLeaseRetryMax)
	}
}

func newKeyLeaseID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate a key lease id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

type keyLeaseAnswer struct {
	node  NodeID
	grant *rpc.KeyLeaseGrant
	err   error
}

func (s *ClusteredMetadataStore) acquireKeyLease(bucket, key, id string) ([]*rpc.ReplicationCursor, error) {
	sets := s.lockOwnerSets(bucket, key)
	request := &rpc.KeyLease{Bucket: bucket, Key: key, Lease: id, TtlMs: uint32(keyLeaseTTL.Milliseconds()), LayoutVersion: s.cl.LayoutVersion()}

	nodes := unionOf(sets)
	answers := make(chan keyLeaseAnswer, len(nodes))
	for _, node := range nodes {
		go func() {
			grant, err := s.grantFrom(node, request)
			answers <- keyLeaseAnswer{node: node, grant: grant, err: err}
		}()
	}

	granted := map[NodeID]bool{}
	var writers []*rpc.ReplicationCursor
	var errs []error
	for range nodes {
		answer := <-answers
		switch {
		case answer.err != nil:
			errs = append(errs, answer.err)
		case answer.grant.Granted:
			granted[answer.node] = true
			if w := answer.grant.LastWriter; w != nil {
				writers = append(writers, w)
			}
		}
	}

	for _, set := range sets {
		count := 0
		for _, node := range set.owners {
			if granted[node] {
				count++
			}
		}
		if count < metadataWriteQuorum(len(set.owners), set.tolerance) {
			s.releaseKeyLease(nodes, &rpc.KeyLease{Bucket: bucket, Key: key, Lease: id})
			return nil, errors.Join(errKeyLeaseContended, errors.Join(errs...))
		}
	}
	return writers, nil
}

type lockOwnerSet struct {
	owners    []NodeID
	tolerance int
}

// lockOwnerSets returns the owners of bucket/key in the current layout, and, until every member
// handed its metadata off, in the earlier layouts a member may still act on, each with the node
// losses its layout's metadata survives.
func (s *ClusteredMetadataStore) lockOwnerSets(bucket, key string) []lockOwnerSet {
	sets := []lockOwnerSet{{owners: s.owners(bucket, key), tolerance: s.faultTolerance()}}
	if s.cl.MetadataSettled() {
		return sets
	}
	for _, layout := range s.cl.unsettledLayouts(keyLeaseJointLayouts) {
		tolerance := s.cl.geometryOf(layout).metadataFaultTolerance()
		if owners := shardReplicasIn(layout, bucket, key, 2*tolerance+1); len(owners) > 0 {
			sets = append(sets, lockOwnerSet{owners: owners, tolerance: tolerance})
		}
	}
	return sets
}

func unionOf(sets []lockOwnerSet) []NodeID {
	var out []NodeID
	for _, set := range sets {
		for _, node := range set.owners {
			if !slices.Contains(out, node) {
				out = append(out, node)
			}
		}
	}
	return out
}

func (s *ClusteredMetadataStore) grantFrom(node NodeID, request *rpc.KeyLease) (*rpc.KeyLeaseGrant, error) {
	if node == s.cl.Self() {
		return s.replica.leases.grant(request)
	}
	if !s.reachable(node) {
		return nil, fmt.Errorf("%s: %w", node, ErrPeerUnavailable)
	}

	ctx, cancel := context.WithTimeout(context.Background(), metadataRPCWait)
	defer cancel()
	cli, err := s.pool.Client(ctx, node)
	if err != nil {
		return nil, fmt.Errorf("reach %s: %w", node, err)
	}
	grant, err := cli.LockKey(ctx, request)
	if err != nil {
		return nil, fmt.Errorf("lock key on %s: %w", node, err)
	}
	return grant, nil
}

func (s *ClusteredMetadataStore) unlockKey(bucket, key, id string) {
	s.replica.leases.drop(bucket, key, id)

	request := &rpc.KeyLease{Bucket: bucket, Key: key, Lease: id}
	if s.rt != nil && s.rt.replication != nil {
		request.LastWriter = s.rt.replication.selfCursor()
	}
	s.releaseKeyLease(unionOf(s.lockOwnerSets(bucket, key)), request)
}

// releaseKeyLease frees the lease in the background: an owner that misses the release frees it
// when it expires.
func (s *ClusteredMetadataStore) releaseKeyLease(nodes []NodeID, request *rpc.KeyLease) {
	for _, node := range nodes {
		if node == s.cl.Self() {
			s.replica.leases.release(request)
			continue
		}
		if !s.reachable(node) {
			continue
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), metadataRPCWait)
			defer cancel()
			cli, err := s.pool.Client(ctx, node)
			if err == nil {
				_, err = cli.UnlockKey(ctx, request)
			}
			if err != nil {
				log.Debug().Err(err).Str("owner", string(node)).Str("bucket", request.Bucket).Str("key", request.Key).Msg("Key lease release failed; it expires on its own.")
			}
		}()
	}
}

// awaitSettingsFrom waits until this node pulled the settings each earlier holder of the key had
// written when it let the lease go.
func (s *ClusteredMetadataStore) awaitSettingsFrom(writers []*rpc.ReplicationCursor) error {
	if s.rt == nil {
		return nil
	}
	return s.rt.awaitSettings(context.Background(), writers, settingsCatchUpWait)
}

func (r *Runtime) settingsReached(writer *rpc.ReplicationCursor) (bool, error) {
	cursor, err := readCursor(r.replication.db, NodeID(writer.NodeId))
	if err != nil {
		return false, err
	}
	return cursor.Epoch == writer.Epoch && cursor.Seq >= writer.Seq, nil
}

// unsettledLayouts returns the layouts from the oldest one a member last handed off, up to the
// one before the current layout, at most limit of them.
func (c *Cluster) unsettledLayouts(limit int) []*Layout {
	current := c.LayoutVersion()
	oldest := current
	for _, id := range c.memberIDs() {
		synced, _ := c.metadataSyncedBy(id)
		oldest = min(oldest, synced)
	}
	if current > uint64(limit) {
		oldest = max(oldest, current-uint64(limit))
	}

	var out []*Layout
	for version := max(oldest, 1); version < current; version++ {
		layout, err := GetLayout(version)
		if err != nil {
			continue
		}
		out = append(out, layout)
	}
	return out
}
