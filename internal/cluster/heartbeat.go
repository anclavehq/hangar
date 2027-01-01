package cluster

import (
	"context"
	"fmt"
	"time"

	"github.com/phuslu/log"
	"storj.io/drpc/drpcconn"

	"github.com/anclavehq/hangar/internal/api/rpc"
)

const (
	dialTimeout    = 5 * time.Second
	backoffInitial = time.Second
	backoffMax     = 30 * time.Second
)

func (c *Cluster) RunStalenessLoop(ctx context.Context) error {
	t := time.NewTicker(c.HeartbeatInterval())
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case now := <-t.C:
			c.markStale(now)
		}
	}
}

func (c *Cluster) PeerLoop(ctx context.Context, peerID NodeID, addr string) {
	backoff := backoffInitial
	lastFailure := ""

	for {
		if ctx.Err() != nil {
			return
		}

		dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
		conn, _, err := c.dialer().Dial(dialCtx, peerID, addr)
		cancel()
		if err != nil {
			if failure := err.Error(); failure != lastFailure && ctx.Err() == nil {
				log.Warn().Err(err).Str("node", string(peerID)).Str("addr", addr).Msg("Cannot connect to a cluster node, retrying.")
				lastFailure = failure
			}
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff *= 2
			if backoff > backoffMax {
				backoff = backoffMax
			}
			continue
		}
		backoff = backoffInitial
		lastFailure = ""

		c.runStream(ctx, peerID, conn)
		_ = conn.Close()
	}
}

func (c *Cluster) runStream(ctx context.Context, peerID NodeID, conn *drpcconn.Conn) {
	cli := rpc.NewDRPCClusterClient(conn)

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	stream, err := cli.HeartbeatStream(streamCtx)
	if err != nil {
		return
	}
	defer func() { _ = stream.Close() }()

	errCh := make(chan error, 2)

	go func() {
		for {
			hb, err := stream.Recv()
			if err != nil {
				errCh <- err
				return
			}
			if NodeID(hb.NodeId) != peerID {
				errCh <- fmt.Errorf("%w: heartbeat of %q", ErrUnexpectedPeer, hb.NodeId)
				return
			}
			if hb.ProtoVersion >= rpc.MutualProtoVersion && c.legacyPeers.has(conn) {
				errCh <- ErrAuthFailed
				return
			}
			c.OnHeartbeat(hb)
		}
	}()

	go func() {
		if err := stream.Send(c.BuildHeartbeat()); err != nil {
			errCh <- err
			return
		}

		t := time.NewTicker(c.HeartbeatInterval())
		defer t.Stop()

		for {
			select {
			case <-streamCtx.Done():
				errCh <- streamCtx.Err()
				return
			case <-t.C:
				if err := stream.Send(c.BuildHeartbeat()); err != nil {
					errCh <- err
					return
				}
			}
		}
	}()

	<-errCh
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
