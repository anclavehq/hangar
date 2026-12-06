package cluster

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/storage/ec"
)

const geometryFollowEvery = 5 * time.Second

// ECGeometry is how the cluster stores a chunk: Data plus Parity shards, or replication when both
// are 0.
type ECGeometry struct {
	Data   int `json:"k"`
	Parity int `json:"m"`
}

func (g ECGeometry) Enabled() bool { return g.Data > 0 && g.Parity > 0 }

func (g ECGeometry) Total() int {
	if !g.Enabled() {
		return 0
	}
	return g.Data + g.Parity
}

func (g ECGeometry) String() string {
	if !g.Enabled() {
		return "replication"
	}
	return fmt.Sprintf("%d+%d", g.Data, g.Parity)
}

// metadataFaultTolerance is how many node losses object metadata survives under g, the same
// number as its data.
func (g ECGeometry) metadataFaultTolerance() int {
	return max(1, g.Parity)
}

var encoders sync.Map

func encoderFor(g ECGeometry) (*ec.Encoder, error) {
	if cached, ok := encoders.Load(g); ok {
		return cached.(*ec.Encoder), nil
	}
	enc, err := ec.NewEncoder(g.Data, g.Parity)
	if err != nil {
		return nil, fmt.Errorf("erasure coding %s: %w", g, err)
	}
	actual, _ := encoders.LoadOrStore(g, enc)
	return actual.(*ec.Encoder), nil
}

func (c *Cluster) configuredGeometry() ECGeometry {
	return ECGeometry{Data: c.cfg.ECData, Parity: c.cfg.ECParity}
}

// geometryOf returns the geometry layout l stores chunks with. A layout that recorded none, written
// before 0.18 or before the leader recorded one, follows this node's configuration.
func (c *Cluster) geometryOf(l *Layout) ECGeometry {
	if l == nil || len(l.ECGeometries) == 0 {
		return c.configuredGeometry()
	}
	return l.ECGeometries[len(l.ECGeometries)-1]
}

// Geometry returns the geometry new chunks are stored with.
func (c *Cluster) Geometry() ECGeometry {
	return c.geometryOf(c.Layout())
}

// pastGeometries returns the erasure coding geometries the cluster stored chunks with before the
// current one, most recent first.
func (c *Cluster) pastGeometries() []ECGeometry {
	l := c.Layout()
	if l == nil {
		return nil
	}
	current := c.geometryOf(l)
	var out []ECGeometry
	for _, g := range slices.Backward(l.ECGeometries) {
		if g.Enabled() && g != current && !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

// plainShardGeometry returns the geometry whose shards keep the plain `<chunk>_s<index>` key: the
// first erasure coding geometry the cluster used, which is the one releases before 0.18 wrote.
func (c *Cluster) plainShardGeometry() ECGeometry {
	l := c.Layout()
	if l == nil || len(l.ECGeometries) == 0 {
		return c.configuredGeometry()
	}
	for _, g := range l.ECGeometries {
		if g.Enabled() {
			return g
		}
	}
	return ECGeometry{}
}

func (c *Cluster) shardKey(g ECGeometry, hash string, index int) string {
	if g == c.plainShardGeometry() {
		return ec.ShardKey(hash, index)
	}
	return fmt.Sprintf("%s_e%d-%d_s%d", hash, g.Data, g.Parity, index)
}

// handoffFaultTolerance is the fewest node losses metadata survives under the current layout and
// the earlier ones members may still hand off from: a read asking every member needs all but that
// many to meet any quorum a write reached under one of them.
func (c *Cluster) handoffFaultTolerance() int {
	tolerance := c.Geometry().metadataFaultTolerance()
	for _, l := range c.unsettledLayouts(keyLeaseJointLayouts) {
		tolerance = min(tolerance, c.geometryOf(l).metadataFaultTolerance())
	}
	return tolerance
}

// agreedGeometry returns the geometry every member of the layout is configured with, and false
// while a member is down or configured otherwise.
func (c *Cluster) agreedGeometry() (ECGeometry, bool) {
	want := c.configuredGeometry()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.layout == nil {
		return want, false
	}
	for _, n := range c.layout.Nodes {
		if n.ID == c.cfg.NodeID {
			continue
		}
		state, ok := c.view.Nodes[n.ID]
		if !ok || state.Status != StatusActive || state.Geometry != want {
			return want, false
		}
	}
	return want, true
}

// followConfiguredGeometry switches the layout, on the leader, to the geometry every member is
// configured with once their metadata handoff is done. Anti-entropy then stores the chunks of the
// earlier geometries again in the new one. A layout written before 0.18 records the geometry the
// members agree on at once, since it changes nothing they store.
func (c *Cluster) followConfiguredGeometry() (bool, error) {
	if !c.IsGCLeader() {
		return false, nil
	}
	want, agreed := c.agreedGeometry()
	current := c.Layout()
	if !agreed || current == nil {
		return false, nil
	}
	recorded := len(current.ECGeometries) > 0
	if recorded && (c.geometryOf(current) == want || !c.MetadataSettled()) {
		return false, nil
	}
	if recorded && want.Total() > c.placementNodeCount() {
		return false, fmt.Errorf("erasure coding %s needs %d nodes, the layout places data on %d", want, want.Total(), c.placementNodeCount())
	}

	next := cloneLayout(current)
	next.Version = current.Version + 1
	next.ECGeometries = append(next.ECGeometries, want)
	if err := c.ApplyLayout(next); err != nil {
		return false, err
	}
	return true, nil
}

// RunGeometryFollow applies, on the leader, the erasure coding geometry every node is configured
// with, and tells on each node when its configuration differs from the cluster's.
func (r *Runtime) RunGeometryFollow(ctx context.Context) {
	ticker := time.NewTicker(geometryFollowEvery)
	defer ticker.Stop()

	var lastError, lastDifference string
	for {
		switched, err := r.Cluster.followConfiguredGeometry()
		message := ""
		if err != nil {
			message = err.Error()
		}
		if message != "" && message != lastError {
			log.Warn().Err(err).Msg("Cannot switch the cluster to the configured erasure coding.")
		}
		lastError = message
		if switched {
			log.Info().Str("geometry", r.Cluster.Geometry().String()).Msg("Cluster switched to the configured erasure coding; anti-entropy stores existing chunks again with it.")
		}

		configured, current := r.Cluster.configuredGeometry(), r.Cluster.Geometry()
		difference := ""
		if configured != current {
			difference = configured.String() + " " + current.String()
		}
		if difference != "" && difference != lastDifference {
			log.Info().Str("configured", configured.String()).Str("cluster", current.String()).Msg("This node's erasure coding differs from the cluster's; the cluster switches once every node is configured the same and up.")
		}
		lastDifference = difference

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
