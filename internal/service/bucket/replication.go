package bucket

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/storage"
)

var (
	ErrReplicationNotFound        = errors.New("replication configuration not found")
	ErrReplicationNeedsVersioning = errors.New("replication requires versioning enabled on the bucket")
	ErrVersioningReplicated       = errors.New("versioning cannot be suspended on a bucket with a replication configuration")
	ErrRemoteTargetNotFound       = errors.New("remote target not found")
	ErrRemoteTargetExists         = errors.New("remote target already exists")
	ErrRemoteTargetInUse          = errors.New("remote target is used by a replication rule")

	errReplicationRecordCorrupt = errors.New("stored replication configuration is malformed")
	errRemoteTargetsCorrupt     = errors.New("stored remote targets are malformed")
)

const remoteTargetARNPrefix = "arn:hangar:replication::"

type RemoteTarget struct {
	ID           string `json:"id"`
	Endpoint     string `json:"endpoint"`
	TargetBucket string `json:"target_bucket"`
	Region       string `json:"region"`
	AccessKeyID  string `json:"access_key_id"`
	SealedSecret []byte `json:"sealed_secret"`
	CreatedAt    int64  `json:"created_at"`

	SecretKeyID     string `json:"secret_key_id,omitempty"`
	SealedSecretKey []byte `json:"sealed_secret_key,omitempty"`
}

func (t RemoteTarget) ARN() string {
	return remoteTargetARNPrefix + t.ID + ":" + t.TargetBucket
}

type ReplicationRule struct {
	ID              string        `json:"id"`
	Priority        int           `json:"priority"`
	Enabled         bool          `json:"enabled"`
	Prefix          string        `json:"prefix,omitempty"`
	Tags            []storage.Tag `json:"tags,omitempty"`
	DeleteMarkers   bool          `json:"delete_markers,omitempty"`
	VersionDeletes  bool          `json:"version_deletes,omitempty"`
	ExistingObjects bool          `json:"existing_objects,omitempty"`
	KMSEncrypted    bool          `json:"kms_encrypted,omitempty"`
	TargetARN       string        `json:"target"`
}

func (r ReplicationRule) MatchesKey(key string) bool {
	return r.Enabled && strings.HasPrefix(key, r.Prefix)
}

func (r ReplicationRule) Matches(key string, tags []storage.Tag) bool {
	if !r.MatchesKey(key) {
		return false
	}
	for _, want := range r.Tags {
		if !slices.Contains(tags, want) {
			return false
		}
	}
	return true
}

type ReplicationConfiguration struct {
	Role  string            `json:"role,omitempty"`
	Rules []ReplicationRule `json:"rules"`
}

func (c ReplicationConfiguration) hasEnabledRule() bool {
	return slices.ContainsFunc(c.Rules, func(r ReplicationRule) bool { return r.Enabled })
}

// RuleFor picks, among the rules sending to target that accept the object, the one with the
// highest priority, which is how S3 settles overlapping rules.
func (c ReplicationConfiguration) RuleFor(target string, accepts func(ReplicationRule) bool) (ReplicationRule, bool) {
	var best ReplicationRule
	found := false
	for _, r := range c.Rules {
		if r.TargetARN != target || !accepts(r) {
			continue
		}
		if !found || r.Priority > best.Priority {
			best, found = r, true
		}
	}
	return best, found
}

// RuleForVersion applies the S3 rules for delete markers: only prefix rules can carry them, and the
// winning rule must opt in with DeleteMarkers.
func (c ReplicationConfiguration) RuleForVersion(target string, m *storage.Metadatas) (ReplicationRule, bool) {
	if !m.IsDeleteMarker {
		return c.RuleFor(target, func(r ReplicationRule) bool { return r.Matches(m.Key, m.Tags) })
	}

	rule, ok := c.RuleFor(target, func(r ReplicationRule) bool { return len(r.Tags) == 0 && r.MatchesKey(m.Key) })
	return rule, ok && rule.DeleteMarkers
}

func (c ReplicationConfiguration) VersionDeleteRule(target, key string) (ReplicationRule, bool) {
	return c.RuleFor(target, func(r ReplicationRule) bool { return r.VersionDeletes && r.MatchesKey(key) })
}

func (c ReplicationConfiguration) ExistingObjectsFor(target string) bool {
	return slices.ContainsFunc(c.Rules, func(r ReplicationRule) bool {
		return r.Enabled && r.ExistingObjects && r.TargetARN == target
	})
}

func (c ReplicationConfiguration) Targets() []string {
	var out []string
	for _, r := range c.Rules {
		if r.Enabled && !slices.Contains(out, r.TargetARN) {
			out = append(out, r.TargetARN)
		}
	}
	return out
}

var (
	cachedReplications  = database.NewRecordCache[ReplicationConfiguration]()
	cachedRemoteTargets = database.NewRecordCache[[]RemoteTarget]()
)

func replicationKey(bucket string) []byte {
	return []byte("replication:" + bucket)
}

func remoteTargetsKey(bucket string) []byte {
	return []byte("repltargets:" + bucket)
}

func ReplicationResyncKey(bucket string) []byte {
	return []byte("replresync:" + bucket)
}

func ReplicationHealKey(bucket string) []byte {
	return []byte("replheal:" + bucket)
}

func GetReplication(name string) (ReplicationConfiguration, error) {
	db := database.LocalStore()
	if db == nil {
		return ReplicationConfiguration{}, fmt.Errorf("database not initialized")
	}

	cfg, err := cachedReplications.Get(db, replicationKey(name), decodeReplication)
	switch {
	case err == nil:
		return cfg, nil
	case errors.Is(err, pebble.ErrNotFound):
		return ReplicationConfiguration{}, fmt.Errorf("%w: %s", ErrReplicationNotFound, name)
	default:
		return ReplicationConfiguration{}, fmt.Errorf("load replication configuration of %s: %w", name, err)
	}
}

func decodeReplication(data []byte) (ReplicationConfiguration, error) {
	var cfg ReplicationConfiguration
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%w: %w", errReplicationRecordCorrupt, err)
	}
	return cfg, nil
}

func PutReplication(name string, cfg ReplicationConfiguration) error {
	unlock := lockBucket(name)
	defer unlock()

	info, err := GetBucket(name)
	if err != nil {
		return err
	}
	if info.Versioning() != VersioningActive {
		return fmt.Errorf("%w: %s", ErrReplicationNeedsVersioning, name)
	}

	targets, err := ListRemoteTargets(name)
	if err != nil {
		return err
	}
	for _, r := range cfg.Rules {
		if !slices.ContainsFunc(targets, func(t RemoteTarget) bool { return t.ARN() == r.TargetARN }) {
			return fmt.Errorf("%w: %s", ErrRemoteTargetNotFound, r.TargetARN)
		}
	}

	notifications, err := GetNotification(name)
	if err != nil {
		return err
	}

	cfgData, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal replication configuration of %s: %w", name, err)
	}

	var kept []string
	for _, t := range targets {
		if slices.Contains(cfg.Targets(), t.ARN()) {
			kept = append(kept, t.ID)
		}
	}

	pendingDeletesMu.Lock()
	defer pendingDeletesMu.Unlock()

	dropped, err := unusedTargetPendingDeleteRemovals(name, kept)
	if err != nil {
		return err
	}

	info.HasReplication = true
	info.EmitEvents = len(notifications.Rules) > 0 || cfg.hasEnabledRule()
	return storeEventSettings(info, append(dropped, database.BatchOp{Key: replicationKey(name), Value: cfgData})...)
}

func DeleteReplication(name string) error {
	unlock := lockBucket(name)
	defer unlock()

	info, err := GetBucket(name)
	if err != nil {
		return err
	}

	notifications, err := GetNotification(name)
	if err != nil {
		return err
	}

	pendingDeletesMu.Lock()
	defer pendingDeletesMu.Unlock()

	pendingDeletes, err := bucketPendingDeleteRemovals(name)
	if err != nil {
		return err
	}

	info.HasReplication = false
	info.EmitEvents = len(notifications.Rules) > 0
	return storeEventSettings(info, append(pendingDeletes,
		database.BatchOp{Key: replicationKey(name), Delete: true},
		database.BatchOp{Key: ReplicationResyncKey(name), Delete: true},
		database.BatchOp{Key: ReplicationHealKey(name), Delete: true},
	)...)
}

func storeEventSettings(info *BucketInfo, ops ...database.BatchOp) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	info.UpdatedAt = time.Now().UnixMilli()
	infoData, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("marshal bucket %s: %w", info.Name, err)
	}

	if err := db.ApplyBatch(append(ops, database.BatchOp{Key: bucketKey(info.Name), Value: infoData})); err != nil {
		return fmt.Errorf("store event settings of %s: %w", info.Name, err)
	}
	bumpEventSettings()
	return nil
}

func replicationEmitsEvents(name string) (bool, error) {
	cfg, err := GetReplication(name)
	if errors.Is(err, ErrReplicationNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return cfg.hasEnabledRule(), nil
}

func ListRemoteTargets(name string) ([]RemoteTarget, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	targets, err := cachedRemoteTargets.Get(db, remoteTargetsKey(name), decodeRemoteTargets)
	switch {
	case err == nil:
		return targets, nil
	case errors.Is(err, pebble.ErrNotFound):
		return nil, nil
	default:
		return nil, fmt.Errorf("load remote targets of %s: %w", name, err)
	}
}

func RemoteTargetByARN(name, arn string) (RemoteTarget, error) {
	targets, err := ListRemoteTargets(name)
	if err != nil {
		return RemoteTarget{}, err
	}

	i := slices.IndexFunc(targets, func(t RemoteTarget) bool { return t.ARN() == arn })
	if i < 0 {
		return RemoteTarget{}, fmt.Errorf("%w: %s", ErrRemoteTargetNotFound, arn)
	}
	return targets[i], nil
}

func decodeRemoteTargets(data []byte) ([]RemoteTarget, error) {
	var targets []RemoteTarget
	if err := json.Unmarshal(data, &targets); err != nil {
		return nil, fmt.Errorf("%w: %w", errRemoteTargetsCorrupt, err)
	}
	return targets, nil
}

func AddRemoteTarget(name string, target RemoteTarget) error {
	unlock := lockBucket(name)
	defer unlock()

	if _, err := GetBucket(name); err != nil {
		return err
	}

	targets, err := ListRemoteTargets(name)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(targets, func(t RemoteTarget) bool { return t.ID == target.ID }) {
		return fmt.Errorf("%w: %s", ErrRemoteTargetExists, target.ID)
	}

	return putRemoteTargets(name, append(slices.Clone(targets), target))
}

// UpdateRemoteTarget applies change to the stored target and writes it back when change
// reports a modification.
func UpdateRemoteTarget(name, id string, change func(*RemoteTarget) bool) error {
	unlock := lockBucket(name)
	defer unlock()

	targets, err := ListRemoteTargets(name)
	if err != nil {
		return err
	}

	i := slices.IndexFunc(targets, func(t RemoteTarget) bool { return t.ID == id })
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrRemoteTargetNotFound, id)
	}

	updated := slices.Clone(targets)
	if !change(&updated[i]) {
		return nil
	}
	return putRemoteTargets(name, updated)
}

func RemoveRemoteTarget(name, id string) error {
	unlock := lockBucket(name)
	defer unlock()

	targets, err := ListRemoteTargets(name)
	if err != nil {
		return err
	}

	i := slices.IndexFunc(targets, func(t RemoteTarget) bool { return t.ID == id })
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrRemoteTargetNotFound, id)
	}

	cfg, err := GetReplication(name)
	if err != nil && !errors.Is(err, ErrReplicationNotFound) {
		return err
	}
	arn := targets[i].ARN()
	if slices.ContainsFunc(cfg.Rules, func(r ReplicationRule) bool { return r.TargetARN == arn }) {
		return fmt.Errorf("%w: %s", ErrRemoteTargetInUse, id)
	}

	return putRemoteTargets(name, slices.Delete(slices.Clone(targets), i, i+1))
}

func putRemoteTargets(name string, targets []RemoteTarget) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	if len(targets) == 0 {
		if err := db.Delete(remoteTargetsKey(name)); err != nil {
			return fmt.Errorf("drop remote targets of %s: %w", name, err)
		}
		return nil
	}

	data, err := json.Marshal(targets)
	if err != nil {
		return fmt.Errorf("marshal remote targets of %s: %w", name, err)
	}
	if err := db.Put(remoteTargetsKey(name), data); err != nil {
		return fmt.Errorf("store remote targets of %s: %w", name, err)
	}
	return nil
}
