package bucket

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/storage"
)

var ErrLifecycleNotFound = errors.New("lifecycle configuration not found")

const (
	LifecycleCodeMalformedXML    = "MalformedXML"
	LifecycleCodeInvalidArgument = "InvalidArgument"

	maxLifecycleRuleIDLength   = 255
	maxNewerNoncurrentVersions = 100
)

type LifecycleConfigError struct {
	Code    string
	Message string
}

func (e *LifecycleConfigError) Error() string {
	return e.Message
}

func malformedLifecycle(message string) error {
	return &LifecycleConfigError{Code: LifecycleCodeMalformedXML, Message: message}
}

func invalidLifecycle(message string) error {
	return &LifecycleConfigError{Code: LifecycleCodeInvalidArgument, Message: message}
}

type LifecycleRule struct {
	ID                        string     `json:"id,omitempty"`
	Enabled                   bool       `json:"enabled"`
	Prefix                    string     `json:"prefix,omitempty"`
	Tags                      []Tag      `json:"tags,omitempty"`
	ObjectSizeGreaterThan     *int64     `json:"object_size_greater_than,omitempty"`
	ObjectSizeLessThan        *int64     `json:"object_size_less_than,omitempty"`
	ExpirationDays            int        `json:"expiration_days,omitempty"`
	ExpirationDate            *time.Time `json:"expiration_date,omitempty"`
	ExpiredObjectDeleteMarker bool       `json:"expired_object_delete_marker,omitempty"`
	NoncurrentDays            int        `json:"noncurrent_days,omitempty"`
	NewerNoncurrentVersions   int        `json:"newer_noncurrent_versions,omitempty"`
	AbortMultipartAfterDays   int        `json:"abort_multipart_after_days,omitempty"`
}

type LifecycleConfiguration struct {
	Rules []LifecycleRule `json:"rules"`
}

func (r *LifecycleRule) MatchesKey(key string) bool {
	return strings.HasPrefix(key, r.Prefix)
}

func (r *LifecycleRule) MatchesObject(m *storage.Metadatas) bool {
	if !r.MatchesKey(m.Key) {
		return false
	}
	if r.ObjectSizeGreaterThan != nil && m.Size <= *r.ObjectSizeGreaterThan {
		return false
	}
	if r.ObjectSizeLessThan != nil && m.Size >= *r.ObjectSizeLessThan {
		return false
	}

	for _, want := range r.Tags {
		if !hasTag(m.Tags, want) {
			return false
		}
	}
	return true
}

func (r *LifecycleRule) hasObjectFilter() bool {
	return len(r.Tags) > 0 || r.ObjectSizeGreaterThan != nil || r.ObjectSizeLessThan != nil
}

func hasTag(tags []Tag, want Tag) bool {
	for _, t := range tags {
		if t.Key == want.Key && t.Value == want.Value {
			return true
		}
	}
	return false
}

func ValidateLifecycle(cfg *LifecycleConfiguration) error {
	if cfg == nil || len(cfg.Rules) == 0 {
		return malformedLifecycle("at least one Rule required")
	}

	seenIDs := make(map[string]struct{}, len(cfg.Rules))
	for i := range cfg.Rules {
		r := &cfg.Rules[i]

		if len(r.ID) > maxLifecycleRuleIDLength {
			return invalidLifecycle("ID length should not exceed allowed limit of 255")
		}
		if r.ID != "" {
			if _, dup := seenIDs[r.ID]; dup {
				return invalidLifecycle("Rule ID must be unique. Found same ID for more than one rule")
			}
			seenIDs[r.ID] = struct{}{}
		}

		if err := validateLifecycleFilter(r); err != nil {
			return err
		}
		if err := validateLifecycleActions(r); err != nil {
			return err
		}
	}
	return nil
}

func validateLifecycleFilter(r *LifecycleRule) error {
	seenKeys := make(map[string]struct{}, len(r.Tags))
	for _, t := range r.Tags {
		if t.Key == "" || len(t.Key) > MaxTagKeyLen || len(t.Value) > MaxTagValueLen {
			return invalidLifecycle("The TagKey you have provided is invalid")
		}
		if _, dup := seenKeys[t.Key]; dup {
			return invalidLifecycle("Duplicate Tag Keys are not allowed")
		}
		seenKeys[t.Key] = struct{}{}
	}

	if r.ObjectSizeGreaterThan != nil && *r.ObjectSizeGreaterThan < 0 {
		return invalidLifecycle("ObjectSizeGreaterThan must be a non-negative integer")
	}
	if r.ObjectSizeLessThan != nil && *r.ObjectSizeLessThan <= 0 {
		return invalidLifecycle("ObjectSizeLessThan must be a positive integer")
	}
	if r.ObjectSizeGreaterThan != nil && r.ObjectSizeLessThan != nil && *r.ObjectSizeGreaterThan >= *r.ObjectSizeLessThan {
		return invalidLifecycle("ObjectSizeGreaterThan must be less than ObjectSizeLessThan")
	}
	return nil
}

func (r *LifecycleRule) HasExpiration() bool {
	return r.ExpirationDays > 0 || r.ExpirationDate != nil || r.ExpiredObjectDeleteMarker
}

func validateLifecycleActions(r *LifecycleRule) error {
	if !r.HasExpiration() && !r.HasNoncurrentExpiration() && r.AbortMultipartAfterDays == 0 {
		return malformedLifecycle("Rule must have at least one action")
	}
	if r.ExpirationDays < 0 {
		return invalidLifecycle("'Days' for Expiration action must be a positive integer")
	}
	if r.AbortMultipartAfterDays < 0 {
		return invalidLifecycle("'DaysAfterInitiation' for AbortIncompleteMultipartUpload action must be a positive integer")
	}
	if r.AbortMultipartAfterDays > 0 && r.hasObjectFilter() {
		return invalidLifecycle("AbortIncompleteMultipartUpload cannot be specified with Tags or object size filters")
	}
	if err := validateLifecycleNoncurrent(r); err != nil {
		return err
	}
	return validateLifecycleExpiration(r)
}

func (r *LifecycleRule) HasNoncurrentExpiration() bool {
	return r.NoncurrentDays > 0
}

func validateLifecycleNoncurrent(r *LifecycleRule) error {
	if r.NoncurrentDays < 0 {
		return invalidLifecycle("'NoncurrentDays' for NoncurrentVersionExpiration action must be a positive integer")
	}
	if r.NewerNoncurrentVersions < 0 || r.NewerNoncurrentVersions > maxNewerNoncurrentVersions {
		return invalidLifecycle("'NewerNoncurrentVersions' for NoncurrentVersionExpiration action must be a positive integer up to 100")
	}
	if r.NewerNoncurrentVersions > 0 && r.NoncurrentDays == 0 {
		return invalidLifecycle("'NoncurrentDays' for NoncurrentVersionExpiration action must be a positive integer")
	}
	return nil
}

func validateLifecycleExpiration(r *LifecycleRule) error {
	if r.ExpirationDays > 0 && r.ExpirationDate != nil {
		return malformedLifecycle("Expiration cannot have both Days and Date")
	}
	if r.ExpiredObjectDeleteMarker && (r.ExpirationDays > 0 || r.ExpirationDate != nil) {
		return invalidLifecycle("ExpiredObjectDeleteMarker cannot be specified with Days or Date in a Lifecycle Expiration Policy")
	}
	if r.ExpiredObjectDeleteMarker && r.hasObjectFilter() {
		return invalidLifecycle("ExpiredObjectDeleteMarker cannot be specified with Tags or object size filters")
	}
	if r.ExpirationDate != nil && !isMidnightUTC(*r.ExpirationDate) {
		return invalidLifecycle("'Date' must be at midnight GMT")
	}
	return nil
}

func isMidnightUTC(t time.Time) bool {
	return t.UTC().Equal(t.UTC().Truncate(24 * time.Hour))
}

func lifecycleKey(bucket string) []byte {
	return []byte(fmt.Sprintf("lifecycle:%s", bucket))
}

func PutLifecycle(bucket string, cfg *LifecycleConfiguration) error {
	if err := ValidateLifecycle(cfg); err != nil {
		return err
	}

	unlock := lockBucket(bucket)
	defer unlock()

	if _, err := GetBucket(bucket); err != nil {
		return err
	}

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("encode lifecycle of %s: %w", bucket, err)
	}
	return db.Put(lifecycleKey(bucket), data)
}

func GetLifecycle(bucket string) (*LifecycleConfiguration, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	data, err := db.Get(lifecycleKey(bucket))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrLifecycleNotFound
		}
		return nil, err
	}

	var cfg LifecycleConfiguration
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("decode lifecycle of %s: %w", bucket, err)
	}
	return &cfg, nil
}

func DeleteLifecycle(bucket string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	return db.Delete(lifecycleKey(bucket))
}
