package s3

import (
	"encoding/xml"
	"errors"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

type lifecycleExpirationXML struct {
	Days                      *int    `xml:"Days,omitempty"`
	Date                      *string `xml:"Date,omitempty"`
	ExpiredObjectDeleteMarker *bool   `xml:"ExpiredObjectDeleteMarker,omitempty"`
}

const lifecycleDateLayout = "2006-01-02T15:04:05.000Z"

type lifecycleNoncurrentExpirationXML struct {
	NoncurrentDays          *int `xml:"NoncurrentDays,omitempty"`
	NewerNoncurrentVersions *int `xml:"NewerNoncurrentVersions,omitempty"`
}

type lifecycleTransitionXML struct {
	StorageClass string `xml:"StorageClass"`
}

type lifecycleAbortMultipartXML struct {
	DaysAfterInitiation *int `xml:"DaysAfterInitiation,omitempty"`
}

type lifecycleTagXML struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

type lifecycleAndXML struct {
	Prefix                *string           `xml:"Prefix,omitempty"`
	Tags                  []lifecycleTagXML `xml:"Tag"`
	ObjectSizeGreaterThan *int64            `xml:"ObjectSizeGreaterThan,omitempty"`
	ObjectSizeLessThan    *int64            `xml:"ObjectSizeLessThan,omitempty"`
}

type lifecycleFilterXML struct {
	Prefix                *string           `xml:"Prefix,omitempty"`
	Tags                  []lifecycleTagXML `xml:"Tag"`
	ObjectSizeGreaterThan *int64            `xml:"ObjectSizeGreaterThan,omitempty"`
	ObjectSizeLessThan    *int64            `xml:"ObjectSizeLessThan,omitempty"`
	And                   *lifecycleAndXML  `xml:"And,omitempty"`
}

type lifecycleRuleXML struct {
	ID                             string                            `xml:"ID,omitempty"`
	Status                         string                            `xml:"Status"`
	Prefix                         *string                           `xml:"Prefix,omitempty"`
	Filter                         *lifecycleFilterXML               `xml:"Filter,omitempty"`
	Expiration                     *lifecycleExpirationXML           `xml:"Expiration,omitempty"`
	NoncurrentVersionExpiration    *lifecycleNoncurrentExpirationXML `xml:"NoncurrentVersionExpiration,omitempty"`
	AbortIncompleteMultipartUpload *lifecycleAbortMultipartXML       `xml:"AbortIncompleteMultipartUpload,omitempty"`
	Transitions                    []lifecycleTransitionXML          `xml:"Transition"`
	NoncurrentVersionTransitions   []lifecycleTransitionXML          `xml:"NoncurrentVersionTransition"`
}

const lifecycleCodeInvalidStorageClass = "InvalidStorageClass"

type lifecycleConfigurationXML struct {
	XMLName xml.Name           `xml:"LifecycleConfiguration"`
	Xmlns   string             `xml:"xmlns,attr,omitempty"`
	Rules   []lifecycleRuleXML `xml:"Rule"`
}

func malformedLifecycleXML(message string) error {
	return &bucket.LifecycleConfigError{Code: bucket.LifecycleCodeMalformedXML, Message: message}
}

func invalidLifecycleXML(message string) error {
	return &bucket.LifecycleConfigError{Code: bucket.LifecycleCodeInvalidArgument, Message: message}
}

func toLifecycleXML(cfg *bucket.LifecycleConfiguration) lifecycleConfigurationXML {
	out := lifecycleConfigurationXML{Xmlns: xmlNamespace}

	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		rx := lifecycleRuleXML{ID: r.ID, Status: "Disabled", Filter: toLifecycleFilterXML(r)}
		if r.Enabled {
			rx.Status = "Enabled"
		}

		rx.Expiration = toLifecycleExpirationXML(r)
		if r.NoncurrentDays > 0 {
			rx.NoncurrentVersionExpiration = &lifecycleNoncurrentExpirationXML{NoncurrentDays: intPtr(r.NoncurrentDays)}
			if r.NewerNoncurrentVersions > 0 {
				rx.NoncurrentVersionExpiration.NewerNoncurrentVersions = intPtr(r.NewerNoncurrentVersions)
			}
		}
		if r.AbortMultipartAfterDays > 0 {
			rx.AbortIncompleteMultipartUpload = &lifecycleAbortMultipartXML{DaysAfterInitiation: intPtr(r.AbortMultipartAfterDays)}
		}

		out.Rules = append(out.Rules, rx)
	}
	return out
}

func toLifecycleExpirationXML(r *bucket.LifecycleRule) *lifecycleExpirationXML {
	switch {
	case r.ExpirationDays > 0:
		return &lifecycleExpirationXML{Days: intPtr(r.ExpirationDays)}
	case r.ExpirationDate != nil:
		date := r.ExpirationDate.UTC().Format(lifecycleDateLayout)
		return &lifecycleExpirationXML{Date: &date}
	case r.ExpiredObjectDeleteMarker:
		marker := true
		return &lifecycleExpirationXML{ExpiredObjectDeleteMarker: &marker}
	}
	return nil
}

func toLifecycleFilterXML(r *bucket.LifecycleRule) *lifecycleFilterXML {
	tags := make([]lifecycleTagXML, 0, len(r.Tags))
	for _, t := range r.Tags {
		tags = append(tags, lifecycleTagXML{Key: t.Key, Value: t.Value})
	}

	var prefix *string
	conditions := len(tags)
	if r.Prefix != "" {
		prefix = stringPtr(r.Prefix)
		conditions++
	}
	if r.ObjectSizeGreaterThan != nil {
		conditions++
	}
	if r.ObjectSizeLessThan != nil {
		conditions++
	}

	switch conditions {
	case 0:
		return &lifecycleFilterXML{Prefix: stringPtr("")}
	case 1:
		return &lifecycleFilterXML{
			Prefix:                prefix,
			Tags:                  tags,
			ObjectSizeGreaterThan: r.ObjectSizeGreaterThan,
			ObjectSizeLessThan:    r.ObjectSizeLessThan,
		}
	}

	return &lifecycleFilterXML{And: &lifecycleAndXML{
		Prefix:                prefix,
		Tags:                  tags,
		ObjectSizeGreaterThan: r.ObjectSizeGreaterThan,
		ObjectSizeLessThan:    r.ObjectSizeLessThan,
	}}
}

func fromLifecycleXML(in *lifecycleConfigurationXML) (*bucket.LifecycleConfiguration, error) {
	if len(in.Rules) == 0 {
		return nil, malformedLifecycleXML("at least one Rule required")
	}

	cfg := &bucket.LifecycleConfiguration{}
	for i := range in.Rules {
		rule, err := fromLifecycleRuleXML(&in.Rules[i])
		if err != nil {
			return nil, err
		}
		cfg.Rules = append(cfg.Rules, rule)
	}
	return cfg, nil
}

func fromLifecycleRuleXML(r *lifecycleRuleXML) (bucket.LifecycleRule, error) {
	if r.Status != "Enabled" && r.Status != "Disabled" {
		return bucket.LifecycleRule{}, malformedLifecycleXML("Status must be Enabled or Disabled")
	}

	if len(r.Transitions) > 0 || len(r.NoncurrentVersionTransitions) > 0 {
		return bucket.LifecycleRule{}, &bucket.LifecycleConfigError{Code: lifecycleCodeInvalidStorageClass, Message: "The storage class you specified is not valid"}
	}

	rule := bucket.LifecycleRule{ID: r.ID, Enabled: r.Status == "Enabled"}

	if err := applyLifecycleFilterXML(&rule, r); err != nil {
		return bucket.LifecycleRule{}, err
	}
	if err := applyLifecycleActionsXML(&rule, r); err != nil {
		return bucket.LifecycleRule{}, err
	}
	return rule, nil
}

func applyLifecycleFilterXML(rule *bucket.LifecycleRule, r *lifecycleRuleXML) error {
	if r.Prefix != nil && r.Filter != nil {
		return malformedLifecycleXML("Rule cannot have both Prefix and Filter")
	}
	if r.Prefix != nil {
		rule.Prefix = *r.Prefix
		return nil
	}
	if r.Filter == nil {
		return nil
	}

	f := r.Filter
	conditions := len(f.Tags)
	for _, set := range []bool{f.Prefix != nil, f.ObjectSizeGreaterThan != nil, f.ObjectSizeLessThan != nil, f.And != nil} {
		if set {
			conditions++
		}
	}
	if conditions > 1 {
		return malformedLifecycleXML("Filter must have exactly one of Prefix, Tag, ObjectSizeGreaterThan, ObjectSizeLessThan or And")
	}

	if f.And == nil {
		setLifecycleConditions(rule, f.Prefix, f.Tags, f.ObjectSizeGreaterThan, f.ObjectSizeLessThan)
		return nil
	}

	a := f.And
	setLifecycleConditions(rule, a.Prefix, a.Tags, a.ObjectSizeGreaterThan, a.ObjectSizeLessThan)
	return nil
}

func setLifecycleConditions(rule *bucket.LifecycleRule, prefix *string, tags []lifecycleTagXML, greaterThan, lessThan *int64) {
	if prefix != nil {
		rule.Prefix = *prefix
	}
	for _, t := range tags {
		rule.Tags = append(rule.Tags, bucket.Tag{Key: t.Key, Value: t.Value})
	}
	rule.ObjectSizeGreaterThan = greaterThan
	rule.ObjectSizeLessThan = lessThan
}

func applyLifecycleActionsXML(rule *bucket.LifecycleRule, r *lifecycleRuleXML) error {
	if r.Expiration == nil && r.NoncurrentVersionExpiration == nil && r.AbortIncompleteMultipartUpload == nil {
		return malformedLifecycleXML("Rule must have at least one action")
	}

	if r.Expiration != nil {
		if err := applyLifecycleExpirationXML(rule, r.Expiration); err != nil {
			return err
		}
	}

	if n := r.NoncurrentVersionExpiration; n != nil {
		if n.NoncurrentDays == nil || *n.NoncurrentDays <= 0 {
			return invalidLifecycleXML("'NoncurrentDays' for NoncurrentVersionExpiration action must be a positive integer")
		}
		if n.NewerNoncurrentVersions != nil && *n.NewerNoncurrentVersions <= 0 {
			return invalidLifecycleXML("'NewerNoncurrentVersions' for NoncurrentVersionExpiration action must be a positive integer up to 100")
		}

		rule.NoncurrentDays = *n.NoncurrentDays
		if n.NewerNoncurrentVersions != nil {
			rule.NewerNoncurrentVersions = *n.NewerNoncurrentVersions
		}
	}

	if a := r.AbortIncompleteMultipartUpload; a != nil {
		if a.DaysAfterInitiation == nil || *a.DaysAfterInitiation <= 0 {
			return invalidLifecycleXML("'DaysAfterInitiation' for AbortIncompleteMultipartUpload action must be a positive integer")
		}
		rule.AbortMultipartAfterDays = *a.DaysAfterInitiation
	}
	return nil
}

func applyLifecycleExpirationXML(rule *bucket.LifecycleRule, e *lifecycleExpirationXML) error {
	if e.Days == nil && e.Date == nil && e.ExpiredObjectDeleteMarker == nil {
		return malformedLifecycleXML("Expiration must have Days, Date or ExpiredObjectDeleteMarker")
	}

	if e.Days != nil {
		if *e.Days <= 0 {
			return invalidLifecycleXML("'Days' for Expiration action must be a positive integer")
		}
		rule.ExpirationDays = *e.Days
	}

	if e.Date != nil {
		date, err := parseLifecycleDate(*e.Date)
		if err != nil {
			return invalidLifecycleXML("Invalid Date: must be an ISO 8601 date at midnight GMT")
		}
		rule.ExpirationDate = &date
	}

	if e.ExpiredObjectDeleteMarker != nil {
		rule.ExpiredObjectDeleteMarker = *e.ExpiredObjectDeleteMarker
	}
	return nil
}

func parseLifecycleDate(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if date, err := time.Parse(time.RFC3339, raw); err == nil {
		return date, nil
	}
	return time.Parse(time.DateOnly, raw)
}

func intPtr(v int) *int { return &v }

func stringPtr(v string) *string { return &v }

func writeLifecycleConfigError(c *fiber.Ctx, err error, resource string) error {
	var cfgErr *bucket.LifecycleConfigError
	if errors.As(err, &cfgErr) {
		return writeError(c, fiber.StatusBadRequest, cfgErr.Code, cfgErr.Message, resource)
	}
	return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), resource)
}

func handleGetBucketLifecycle(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	cfg, err := bucket.GetLifecycle(name)
	if err != nil {
		if errors.Is(err, bucket.ErrLifecycleNotFound) {
			return writeError(c, fiber.StatusNotFound, "NoSuchLifecycleConfiguration", "The lifecycle configuration does not exist", "/"+name)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return writeXML(c, fiber.StatusOK, toLifecycleXML(cfg))
}

func handlePutBucketLifecycle(c *fiber.Ctx) error {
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
	if len(body) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "empty lifecycle body", "/"+name)
	}

	var in lifecycleConfigurationXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}

	cfg, err := fromLifecycleXML(&in)
	if err != nil {
		return writeLifecycleConfigError(c, err, "/"+name)
	}
	if err := bucket.PutLifecycle(name, cfg); err != nil {
		return writeLifecycleConfigError(c, err, "/"+name)
	}
	return sendEmptyOK(c)
}

func handleDeleteBucketLifecycle(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}
	if err := bucket.DeleteLifecycle(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return c.SendStatus(fiber.StatusNoContent)
}
