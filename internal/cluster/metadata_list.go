package cluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
)

const metadataListBuffer = 64

type listedCopy struct {
	entry *rpc.MetadataEntry
	err   error
}

type metadataListSource struct {
	node   NodeID
	copies <-chan listedCopy
	head   *rpc.MetadataEntry
}

// advance moves to the next copy of the source. A source that stays silent longer than an RPC
// may take counts as failed, so one stuck member cannot hang the listing.
func (src *metadataListSource) advance() error {
	src.head = nil
	select {
	case listed, ok := <-src.copies:
		if !ok {
			return nil
		}
		if listed.err != nil {
			return listed.err
		}
		src.head = listed.entry
		return nil
	case <-time.After(metadataRPCWait):
		return fmt.Errorf("%s: listing stalled: %w", src.node, ErrPeerUnavailable)
	}
}

func listedBallot(e *rpc.MetadataEntry) ballot {
	return ballot{clock: e.GetClock(), origin: e.GetOrigin()}
}

// ListRaw calls fn, in key order from start on, with the newest copy of each record under prefix
// that is not deleted. It merges the copies of every member: a write reached f + 1 of them, so
// with at most f members unable to answer, every record and its newest copy are seen.
func (s *ClusteredMetadataStore) ListRaw(prefix, start string, fn func(key, val []byte) bool) error {
	suffixPrefix, ok := strings.CutPrefix(prefix, metadataRecordPrefix)
	if !ok {
		return fmt.Errorf("list %q: not an object metadata prefix", prefix)
	}
	suffixStart := strings.TrimPrefix(start, metadataRecordPrefix)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	members := s.cl.memberIDs()
	if len(members) == 0 {
		members = []NodeID{s.cl.Self()}
	}
	handoff := s.cl.MetadataHandoffPending()
	tolerance := s.faultTolerance()
	if handoff {
		tolerance = s.cl.handoffFaultTolerance()
	}

	var errs []error
	failed := func() error {
		if len(errs) <= tolerance {
			return nil
		}
		return errors.Join(fmt.Errorf("list metadata %s: %w: %d members did not answer, at most %d may fail", prefix, storage.ErrDrivesUnavailable, len(errs), tolerance), errors.Join(errs...))
	}

	sources := make([]*metadataListSource, 0, len(members))
	for _, id := range members {
		src := &metadataListSource{node: id, copies: s.openList(ctx, id, suffixPrefix, suffixStart)}
		if err := src.advance(); err != nil {
			errs = append(errs, err)
			continue
		}
		sources = append(sources, src)
	}
	if err := failed(); err != nil {
		return err
	}

	for {
		key, found := lowestListedKey(sources)
		if !found {
			return nil
		}

		holders := s.listHolders(key, handoff)
		var newest *rpc.MetadataEntry
		for _, src := range sources {
			if src.head == nil || src.head.Key != key {
				continue
			}
			if holders == nil || slices.Contains(holders, src.node) {
				if newest == nil || listedBallot(src.head).newerThan(listedBallot(newest)) {
					newest = src.head
				}
			}
			if err := src.advance(); err != nil {
				errs = append(errs, err)
			}
		}
		if err := failed(); err != nil {
			return err
		}

		if newest != nil && !newest.Tombstone && !fn([]byte(metadataRecordPrefix+key), newest.Metadata) {
			return nil
		}
	}
}

func lowestListedKey(sources []*metadataListSource) (string, bool) {
	key, found := "", false
	for _, src := range sources {
		if src.head != nil && (!found || src.head.Key < key) {
			key, found = src.head.Key, true
		}
	}
	return key, found
}

// listHolders returns the nodes whose copy of key counts, or nil when any member's does. Once
// every member handed its copies to the owners, a copy outside them is a leftover that may predate
// a deletion whose tombstone is gone.
func (s *ClusteredMetadataStore) listHolders(key string, handoff bool) []NodeID {
	if handoff {
		return nil
	}
	bucket, objectKey, _ := strings.Cut(key, "/")
	return s.owners(bucket, objectKey)
}

func (s *ClusteredMetadataStore) openList(ctx context.Context, id NodeID, prefix, start string) <-chan listedCopy {
	copies := make(chan listedCopy, metadataListBuffer)
	send := func(listed listedCopy) bool {
		select {
		case copies <- listed:
			return true
		case <-ctx.Done():
			return false
		}
	}

	go func() {
		defer close(copies)

		var err error
		if id == s.cl.Self() {
			err = s.listLocal(prefix, start, send)
		} else {
			err = s.listRemote(ctx, id, prefix, start, send)
		}
		if err != nil {
			send(listedCopy{err: err})
		}
	}()
	return copies
}

func (s *ClusteredMetadataStore) listLocal(prefix, start string, send func(listedCopy) bool) error {
	if err := s.replica.serving(); err != nil {
		return fmt.Errorf("%s: %w", s.cl.Self(), err)
	}
	return s.replica.scan(prefix, start, func(entry *rpc.MetadataEntry) bool {
		return send(listedCopy{entry: entry})
	})
}

func (s *ClusteredMetadataStore) listRemote(ctx context.Context, id NodeID, prefix, start string, send func(listedCopy) bool) error {
	if !s.reachable(id) {
		return fmt.Errorf("%s: %w", id, ErrPeerUnavailable)
	}

	dialCtx, cancel := context.WithTimeout(ctx, metadataRPCWait)
	cli, err := s.pool.Client(dialCtx, id)
	cancel()
	if err != nil {
		return fmt.Errorf("reach %s: %w", id, err)
	}

	stream, err := cli.ListMetadata(ctx, &rpc.ListRequest{Prefix: prefix, Start: start})
	if err != nil {
		return fmt.Errorf("list metadata on %s: %w", id, err)
	}
	defer func() { _ = stream.Close() }()
	for {
		entry, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("list metadata on %s: %w", id, err)
		}
		if !send(listedCopy{entry: entry}) {
			return nil
		}
	}
}
