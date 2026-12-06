package cluster

import (
	"encoding/binary"
	"fmt"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	metadataSyncedKey   = "rstate:metadata-synced"
	metadataRestoredKey = "rstate:metadata-restored"
)

func (c *Cluster) memberIDs() []NodeID {
	nodes := c.layoutNodes()
	out := make([]NodeID, len(nodes))
	for i, n := range nodes {
		out[i] = NodeID(n.ID)
	}
	return out
}

// metadataSyncedBy returns the last layout version for which member finished handing its metadata
// to the owners, as it reported in its heartbeats, and whether it is up.
func (c *Cluster) metadataSyncedBy(member NodeID) (uint64, bool) {
	if member == c.cfg.NodeID {
		return c.metadataSynced.Load(), true
	}

	c.mu.RLock()
	defer c.mu.RUnlock()
	ns, ok := c.view.Nodes[member]
	return ns.MetadataSynced, ok && ns.Status == StatusActive
}

// MetadataHandoffPending reports whether an up member has not yet handed the metadata it holds to
// the owners of the current layout. Until it has, a record may live only on its former owners.
func (c *Cluster) MetadataHandoffPending() bool {
	current := c.LayoutVersion()
	for _, id := range c.memberIDs() {
		if synced, up := c.metadataSyncedBy(id); up && synced < current {
			return true
		}
	}
	return false
}

// MetadataSettled reports whether every member, up or down, last reported a finished handoff for
// the current layout. Only then can no member hold a copy older than the owners' outside them.
func (c *Cluster) MetadataSettled() bool {
	current := c.LayoutVersion()
	for _, id := range c.memberIDs() {
		if synced, _ := c.metadataSyncedBy(id); synced < current {
			return false
		}
	}
	return true
}

func (c *Cluster) setMetadataSynced(version uint64) error {
	db := database.LocalStore()
	if db == nil {
		return storage.ErrDatabaseClosed
	}

	var raw [8]byte
	binary.BigEndian.PutUint64(raw[:], version)
	if err := db.PutSilent([]byte(metadataSyncedKey), raw[:]); err != nil {
		return fmt.Errorf("record metadata handoff of layout %d: %w", version, err)
	}
	c.metadataSynced.Store(version)
	return nil
}

func (c *Cluster) loadMetadataSynced(db *database.PebbleDB) error {
	synced, _, err := readUint64(db, metadataSyncedKey)
	if err != nil {
		return err
	}
	c.metadataSynced.Store(synced)
	return nil
}
