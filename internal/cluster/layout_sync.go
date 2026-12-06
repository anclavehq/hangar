package cluster

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

const layoutFetchTimeout = 5 * time.Second

// catchUpLayout also handles a version equal to the current one: two nodes that applied a layout
// at the same version converge on the record the replication log kept, the one with the higher
// ballot, so every node ends up running the same layout.
func (r *Runtime) catchUpLayout(ctx context.Context, version uint64, peers []NodeID) error {
	current := r.Cluster.LayoutVersion()
	if version == current && version > 0 {
		return r.refreshCurrentLayout(version)
	}
	if version < current {
		return nil
	}

	local, err := GetLayout(version)
	switch {
	case err == nil:
		err = r.Cluster.AdoptLayout(local)
		if !errors.Is(err, ErrLayoutSignature) {
			return wrapAdoptError(version, err)
		}
	case !errors.Is(err, ErrLayoutNotFound):
		return fmt.Errorf("catch up to layout v%d: %w", version, err)
	}

	fetched, err := r.fetchLayout(ctx, version, peers)
	if err != nil {
		return fmt.Errorf("catch up to layout v%d: %w", version, err)
	}
	return wrapAdoptError(version, r.Cluster.AdoptLayout(fetched))
}

func wrapAdoptError(version uint64, err error) error {
	if err != nil {
		return fmt.Errorf("adopt layout v%d: %w", version, err)
	}
	return nil
}

func (r *Runtime) refreshCurrentLayout(version uint64) error {
	stored, err := GetLayout(version)
	if err != nil {
		return fmt.Errorf("read layout v%d: %w", version, err)
	}
	if err := r.Cluster.ReplaceLayout(stored); err != nil {
		return fmt.Errorf("replace layout v%d: %w", version, err)
	}
	return nil
}

func (r *Runtime) fetchLayout(ctx context.Context, version uint64, peers []NodeID) (*Layout, error) {
	lastErr := ErrLayoutNotFound
	for _, peer := range peers {
		if peer == r.Cluster.Self() {
			continue
		}

		cli, err := r.Pool.Client(ctx, peer)
		if err != nil {
			lastErr = err
			continue
		}

		resp, err := cli.GetLayout(ctx, &rpc.LayoutRequest{Version: version})
		if err != nil {
			lastErr = fmt.Errorf("get layout from %s: %w", peer, err)
			continue
		}

		l, err := UnmarshalLayout(resp.SignedLayout)
		if err != nil {
			lastErr = fmt.Errorf("decode layout from %s: %w", peer, err)
			continue
		}
		if l.Version != version {
			lastErr = fmt.Errorf("%w: %s answered v%d for v%d", ErrLayoutInvalid, peer, l.Version, version)
			continue
		}
		return l, nil
	}
	return nil, lastErr
}

func (r *Runtime) onPeerLayoutAhead(peer NodeID, version uint64) {
	r.catchUpLayoutInBackground(version, []NodeID{peer})
}

func (r *Runtime) catchUpLayoutInBackground(version uint64, peers []NodeID) {
	if r.ctx == nil || r.ctx.Err() != nil {
		return
	}
	if !r.layoutPullRunning.CompareAndSwap(false, true) {
		return
	}

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer r.layoutPullRunning.Store(false)

		ctx, cancel := context.WithTimeout(r.ctx, layoutFetchTimeout)
		defer cancel()
		_ = r.catchUpLayout(ctx, version, peers)
	}()
}

func decodeLayoutPointer(value []byte) (uint64, bool) {
	if len(value) != 8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(value), true
}
