package admin

import (
	"strconv"

	"github.com/anclavehq/hangar/internal/api/http/response"
	"github.com/anclavehq/hangar/internal/cluster"
	"github.com/gofiber/fiber/v2"
)

type clusterNodeOut struct {
	ID         string   `json:"id"`
	Addr       string   `json:"addr"`
	Zone       string   `json:"zone,omitempty"`
	Capacity   int64    `json:"capacity,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Generation uint64   `json:"generation"`
	LastSeenMS int64    `json:"last_seen_ms"`
	Status     string   `json:"status"`
	Protocol   uint32   `json:"protocol,omitempty"`
}

func ClusterStatus(c *fiber.Ctx) error {
	cl := cluster.Global()
	if cl == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}

	v := cl.View()

	nodes := make([]clusterNodeOut, 0, len(v.Nodes))
	for _, n := range v.Nodes {
		nodes = append(nodes, clusterNodeOut{
			ID:         string(n.ID),
			Addr:       n.Addr,
			Zone:       n.Zone,
			Capacity:   n.Capacity,
			Tags:       n.Tags,
			Generation: n.Generation,
			LastSeenMS: n.LastSeen.UnixMilli(),
			Status:     n.Status.String(),
			Protocol:   n.Protocol,
		})
	}

	rebalances := uint64(0)
	if rt := cluster.GlobalRuntime(); rt != nil {
		rebalances = rt.RebalanceCount()
	}

	return response.JSON(c, fiber.Map{
		"self":             string(cl.Self()),
		"view_version":     v.Version,
		"layout_version":   cl.LayoutVersion(),
		"erasure_coding":   cl.Geometry().String(),
		"protocol":         cl.ClusterProtocol(),
		"heartbeat_ms":     int(cl.HeartbeatInterval().Milliseconds()),
		"nodes":            nodes,
		"eager_rebalances": rebalances,
	})
}

func ClusterLayoutGet(c *fiber.Ctx) error {
	cl := cluster.Global()
	if cl == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	l := cl.Layout()
	if l == nil {
		return response.Error(c, fiber.StatusNotFound, response.CodeNoLayout, "no layout applied")
	}
	return response.JSON(c, l)
}

func ClusterLayoutApply(c *fiber.Ctx) error {
	cl := cluster.Global()
	if cl == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	var l cluster.Layout
	if err := c.BodyParser(&l); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}
	err := cl.ApplyLayout(&l)
	recordAdmin(c, "cluster.layout.apply", "cluster_layout", strconv.FormatUint(l.Version, 10), err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"version": l.Version, "ok": true})
}

func ClusterNodeRemove(c *fiber.Ctx) error {
	cl := cluster.Global()
	if cl == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	id := cluster.NodeID(c.Params("id"))
	if id == "" {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "id required")
	}
	if id == cl.Self() {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "cannot remove self")
	}
	err := cl.RemoveNodeFromLayout(id)
	recordAdmin(c, "cluster.node.remove", "cluster_node", string(id), err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"removed": string(id), "layout_version": cl.LayoutVersion()})
}

func ClusterAntiEntropyRun(c *fiber.Ctx) error {
	rt := cluster.GlobalRuntime()
	if rt == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	stats, err := rt.RunAntiEntropy(c.UserContext())
	recordAdmin(c, "cluster.anti_entropy.run", "cluster", "", err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{
		"scanned":       stats.Scanned,
		"pulled":        stats.Pulled,
		"reconstructed": stats.Reconstructed,
		"deleted":       stats.Deleted,
		"errors":        stats.Errors,
		"duration_ms":   stats.EndedAt.Sub(stats.StartedAt).Milliseconds(),
	})
}

func ClusterDeepScrubRun(c *fiber.Ctx) error {
	rt := cluster.GlobalRuntime()
	if rt == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	cl := cluster.Global()
	if cl == nil || !cl.ECEnabled() {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "deep-scrub requires erasure coding")
	}
	stats, err := rt.RunDeepScrub(c.UserContext())
	recordAdmin(c, "cluster.deep_scrub.run", "cluster", "", err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{
		"scanned":     stats.Scanned,
		"verified":    stats.Verified,
		"corrupt":     stats.Corrupt,
		"repaired":    stats.Repaired,
		"skipped":     stats.Skipped,
		"errors":      stats.Errors,
		"duration_ms": stats.EndedAt.Sub(stats.StartedAt).Milliseconds(),
	})
}

func ClusterSecretStatus(c *fiber.Ctx) error {
	cl := cluster.Global()
	if cl == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	out := fiber.Map{
		"primary_fingerprint": cluster.SecretFingerprint(cl.Secret()),
		"has_previous":        cl.HasPreviousSecret(),
	}
	if cl.HasPreviousSecret() {
		out["previous_fingerprint"] = cluster.SecretFingerprint(cl.PreviousSecret())
	}
	return response.JSON(c, out)
}

func ClusterNodeDrain(c *fiber.Ctx) error {
	cl := cluster.Global()
	if cl == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	id := cluster.NodeID(c.Params("id"))
	if id == "" {
		return response.Error(c, fiber.StatusBadRequest, response.CodeInvalidArgument, "id required")
	}
	err := cl.DrainNodeInLayout(id)
	recordAdmin(c, "cluster.node.drain", "cluster_node", string(id), err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"draining": string(id), "layout_version": cl.LayoutVersion()})
}

type clusterBackupIn struct {
	Dir string `json:"dir"`
}

func ClusterBackupCreate(c *fiber.Ctx) error {
	rt := cluster.GlobalRuntime()
	if rt == nil {
		return response.Error(c, fiber.StatusServiceUnavailable, response.CodeClusterModeDisabled, "cluster mode disabled")
	}
	var in clusterBackupIn
	if err := c.BodyParser(&in); err != nil {
		return response.InvalidBody(c, "Invalid JSON body")
	}
	nodes, err := rt.BackupCluster(c.UserContext(), in.Dir)
	recordAdmin(c, "cluster.backup.create", "cluster", in.Dir, err)

	if err != nil {
		return response.ServiceError(c, err)
	}
	return response.JSON(c, fiber.Map{"dir": in.Dir, "nodes": nodes})
}
