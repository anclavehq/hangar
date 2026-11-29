package s3

import (
	"encoding/xml"
	"errors"

	"github.com/gofiber/fiber/v2"

	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/replication"
	"github.com/sowahq/hangar/internal/storage"
)

const (
	replicationEnabled  = "Enabled"
	replicationDisabled = "Disabled"
)

type ReplicationConfigurationXML struct {
	XMLName xml.Name             `xml:"ReplicationConfiguration"`
	Xmlns   string               `xml:"xmlns,attr,omitempty"`
	Role    string               `xml:"Role"`
	Rules   []replicationRuleXML `xml:"Rule"`
}

type replicationStatusXML struct {
	Status string `xml:"Status"`
}

type replicationTagXML struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

type replicationAndXML struct {
	Prefix string              `xml:"Prefix,omitempty"`
	Tags   []replicationTagXML `xml:"Tag"`
}

type replicationFilterXML struct {
	Prefix *string            `xml:"Prefix"`
	Tag    *replicationTagXML `xml:"Tag"`
	And    *replicationAndXML `xml:"And"`
}

type sourceSelectionXML struct {
	SseKmsEncryptedObjects *replicationStatusXML `xml:"SseKmsEncryptedObjects"`
}

type replicationDestinationXML struct {
	Bucket       string `xml:"Bucket"`
	StorageClass string `xml:"StorageClass,omitempty"`
}

type replicationRuleXML struct {
	ID                        string                    `xml:"ID,omitempty"`
	Priority                  int                       `xml:"Priority,omitempty"`
	Status                    string                    `xml:"Status"`
	Prefix                    *string                   `xml:"Prefix"`
	Filter                    *replicationFilterXML     `xml:"Filter"`
	SourceSelectionCriteria   *sourceSelectionXML       `xml:"SourceSelectionCriteria"`
	ExistingObjectReplication *replicationStatusXML     `xml:"ExistingObjectReplication"`
	DeleteMarkerReplication   *replicationStatusXML     `xml:"DeleteMarkerReplication"`
	DeleteReplication         *replicationStatusXML     `xml:"DeleteReplication"`
	Destination               replicationDestinationXML `xml:"Destination"`
}

type invalidReplicationError struct {
	message string
}

func (e *invalidReplicationError) Error() string {
	return e.message
}

func replicationStatusEnabled(s *replicationStatusXML) bool {
	return s != nil && s.Status == replicationEnabled
}

func replicationStatusOf(enabled bool) *replicationStatusXML {
	if enabled {
		return &replicationStatusXML{Status: replicationEnabled}
	}
	return &replicationStatusXML{Status: replicationDisabled}
}

func fromReplicationXML(in ReplicationConfigurationXML) (bucket.ReplicationConfiguration, error) {
	cfg := bucket.ReplicationConfiguration{Role: in.Role}
	for _, r := range in.Rules {
		if r.Status != replicationEnabled && r.Status != replicationDisabled {
			return cfg, &invalidReplicationError{"rule Status must be Enabled or Disabled"}
		}
		if r.Destination.Bucket == "" {
			return cfg, &invalidReplicationError{"rule Destination Bucket is required"}
		}

		rule := bucket.ReplicationRule{
			ID:              r.ID,
			Priority:        r.Priority,
			Enabled:         r.Status == replicationEnabled,
			DeleteMarkers:   replicationStatusEnabled(r.DeleteMarkerReplication),
			VersionDeletes:  replicationStatusEnabled(r.DeleteReplication),
			ExistingObjects: replicationStatusEnabled(r.ExistingObjectReplication),
			TargetARN:       r.Destination.Bucket,
		}
		if r.SourceSelectionCriteria != nil {
			rule.KMSEncrypted = replicationStatusEnabled(r.SourceSelectionCriteria.SseKmsEncryptedObjects)
		}
		if err := applyReplicationFilter(&rule, r); err != nil {
			return cfg, err
		}
		cfg.Rules = append(cfg.Rules, rule)
	}
	return cfg, nil
}

func applyReplicationFilter(rule *bucket.ReplicationRule, r replicationRuleXML) error {
	if r.Prefix != nil {
		if r.Filter != nil {
			return &invalidReplicationError{"a rule takes either Prefix or Filter, not both"}
		}
		rule.Prefix = *r.Prefix
		return nil
	}
	if r.Filter == nil {
		return nil
	}

	f := r.Filter
	set := 0
	if f.Prefix != nil {
		rule.Prefix = *f.Prefix
		set++
	}
	if f.Tag != nil {
		rule.Tags = []storage.Tag{{Key: f.Tag.Key, Value: f.Tag.Value}}
		set++
	}
	if f.And != nil {
		rule.Prefix = f.And.Prefix
		for _, t := range f.And.Tags {
			rule.Tags = append(rule.Tags, storage.Tag{Key: t.Key, Value: t.Value})
		}
		set++
	}
	if set > 1 {
		return &invalidReplicationError{"a Filter takes one of Prefix, Tag or And"}
	}
	return nil
}

func toReplicationXML(cfg bucket.ReplicationConfiguration) ReplicationConfigurationXML {
	out := ReplicationConfigurationXML{Xmlns: xmlNamespace, Role: cfg.Role}
	for _, r := range cfg.Rules {
		rule := replicationRuleXML{
			ID:                        r.ID,
			Priority:                  r.Priority,
			Status:                    replicationDisabled,
			Filter:                    filterXML(r),
			DeleteMarkerReplication:   replicationStatusOf(r.DeleteMarkers),
			DeleteReplication:         replicationStatusOf(r.VersionDeletes),
			ExistingObjectReplication: replicationStatusOf(r.ExistingObjects),
			Destination:               replicationDestinationXML{Bucket: r.TargetARN},
		}
		if r.Enabled {
			rule.Status = replicationEnabled
		}
		if r.KMSEncrypted {
			rule.SourceSelectionCriteria = &sourceSelectionXML{SseKmsEncryptedObjects: replicationStatusOf(true)}
		}
		out.Rules = append(out.Rules, rule)
	}
	return out
}

func filterXML(r bucket.ReplicationRule) *replicationFilterXML {
	switch {
	case len(r.Tags) == 0:
		prefix := r.Prefix
		return &replicationFilterXML{Prefix: &prefix}
	case len(r.Tags) == 1 && r.Prefix == "":
		return &replicationFilterXML{Tag: &replicationTagXML{Key: r.Tags[0].Key, Value: r.Tags[0].Value}}
	}

	and := &replicationAndXML{Prefix: r.Prefix}
	for _, t := range r.Tags {
		and.Tags = append(and.Tags, replicationTagXML{Key: t.Key, Value: t.Value})
	}
	return &replicationFilterXML{And: and}
}

func handleGetBucketReplication(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	cfg, err := bucket.GetReplication(name)
	if errors.Is(err, bucket.ErrReplicationNotFound) {
		return writeError(c, fiber.StatusNotFound, "ReplicationConfigurationNotFoundError", "The replication configuration was not found", "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return writeXML(c, fiber.StatusOK, toReplicationXML(cfg))
}

func handlePutBucketReplication(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	body, err := readControlBody(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}

	var in ReplicationConfigurationXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema.", "/"+name)
	}

	cfg, err := fromReplicationXML(in)
	var invalid *invalidReplicationError
	if errors.As(err, &invalid) {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", invalid.message, "/"+name)
	}

	if err := replication.Configure(c.Context(), name, cfg); err != nil {
		return replicationWriteError(c, name, err)
	}
	return sendEmptyOK(c)
}

func handleDeleteBucketReplication(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	err := replication.Unconfigure(name)
	if err != nil && !errors.Is(err, bucket.ErrReplicationNotFound) {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}

func replicationWriteError(c *fiber.Ctx, name string, err error) error {
	switch {
	case errors.Is(err, bucket.ErrReplicationNeedsVersioning):
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", "Versioning must be 'Enabled' on the bucket to apply a replication configuration", "/"+name)
	case errors.Is(err, replication.ErrTargetNotVersioned):
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", "Destination bucket must have versioning enabled.", "/"+name)
	case errors.Is(err, bucket.ErrRemoteTargetNotFound), errors.Is(err, replication.ErrRulesInvalid):
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", err.Error(), "/"+name)
	case errors.Is(err, replication.ErrTargetUnreachable):
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", err.Error(), "/"+name)
	case errors.Is(err, replication.ErrMasterKeyMissing):
		return writeError(c, fiber.StatusServiceUnavailable, "ServiceUnavailable", err.Error(), "/"+name)
	}
	return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
}
