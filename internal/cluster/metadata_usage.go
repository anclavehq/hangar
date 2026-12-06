package cluster

import (
	"context"
	"errors"
	"fmt"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/storage"
)

func (s metadataService) BucketUsage(bucket string) (*rpc.BucketUsageReply, error) {
	usage, err := storage.ReadBucketUsage(bucket)
	if err != nil {
		return nil, err
	}
	return &rpc.BucketUsageReply{Bytes: usage.Bytes, Objects: usage.Objects}, nil
}

// estimatedUsage estimates the usage of bucket from the copies every member counts. Each object has
// one copy per owner, so the sum over members divided by the number of owners is its usage; the
// members that do not answer are made up for in proportion to those that do.
func (s *ClusteredMetadataStore) estimatedUsage(bucket string) (storage.BucketUsage, error) {
	members := s.cl.memberIDs()
	if len(members) == 0 {
		return storage.ReadBucketUsage(bucket)
	}

	type memberUsage struct {
		usage storage.BucketUsage
		err   error
	}
	results := make(chan memberUsage, len(members))
	for _, id := range members {
		go func() {
			usage, err := s.usageOf(id, bucket)
			results <- memberUsage{usage: usage, err: err}
		}()
	}

	var total storage.BucketUsage
	answered := 0
	var errs []error
	for range members {
		result := <-results
		if result.err != nil {
			errs = append(errs, result.err)
			continue
		}
		total.Bytes += result.usage.Bytes
		total.Objects += result.usage.Objects
		answered++
	}
	if answered == 0 {
		return storage.BucketUsage{}, fmt.Errorf("usage of bucket %s: no member answered: %w", bucket, errors.Join(errs...))
	}

	copies := int64(len(s.owners(bucket, "")))
	scale := func(v int64) int64 {
		return v * int64(len(members)) / int64(answered) / copies
	}
	return storage.BucketUsage{Bytes: scale(total.Bytes), Objects: scale(total.Objects)}, nil
}

func (s *ClusteredMetadataStore) usageOf(id NodeID, bucket string) (storage.BucketUsage, error) {
	if id == s.cl.Self() {
		return storage.ReadBucketUsage(bucket)
	}
	if !s.reachable(id) {
		return storage.BucketUsage{}, fmt.Errorf("%s: %w", id, ErrPeerUnavailable)
	}

	ctx, cancel := context.WithTimeout(context.Background(), metadataRPCWait)
	defer cancel()

	cli, err := s.pool.Client(ctx, id)
	if err != nil {
		return storage.BucketUsage{}, fmt.Errorf("reach %s: %w", id, err)
	}
	reply, err := cli.BucketUsage(ctx, &rpc.BucketUsageRequest{Bucket: bucket})
	if err != nil {
		return storage.BucketUsage{}, fmt.Errorf("read usage of %s from %s: %w", bucket, id, err)
	}
	return storage.BucketUsage{Bytes: reply.Bytes, Objects: reply.Objects}, nil
}
