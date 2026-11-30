package bucket

import (
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/policy"
)

var (
	ErrNoBucketPolicy        = errors.New("bucket has no policy")
	ErrPublicPolicyBlocked   = errors.New("public access block forbids a public bucket policy")
	ErrPublicBucketBlocked   = errors.New("public access block forbids making the bucket public")
	ErrNoPublicAccessBlock   = errors.New("bucket has no public access block configuration")
	cachedPolicies           = database.NewRecordCache[storedPolicy]()
	errStoredPolicyMalformed = errors.New("stored bucket policy is malformed")
)

type PublicAccessBlock struct {
	BlockPublicAcls       bool `json:"block_public_acls"`
	IgnorePublicAcls      bool `json:"ignore_public_acls"`
	BlockPublicPolicy     bool `json:"block_public_policy"`
	RestrictPublicBuckets bool `json:"restrict_public_buckets"`
}

type storedPolicy struct {
	raw []byte
	doc *policy.Document
}

func policyKey(bucket string) []byte {
	return []byte("policy:" + bucket)
}

func (b *BucketInfo) PubliclyReadable() bool {
	return b.Public && (b.PublicAccessBlock == nil || !b.PublicAccessBlock.IgnorePublicAcls)
}

func (b *BucketInfo) RestrictsPublicPolicy() bool {
	return b.PublicAccessBlock != nil && b.PublicAccessBlock.RestrictPublicBuckets
}

func PutPolicy(name string, raw []byte) error {
	doc, err := policy.Parse(raw, name)
	if err != nil {
		return err
	}

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	_, err = updateBucketInfoChecked(name, func(info *BucketInfo) error {
		if info.PublicAccessBlock != nil && info.PublicAccessBlock.BlockPublicPolicy && doc.IsPublic() {
			return ErrPublicPolicyBlocked
		}

		if err := db.Put(policyKey(name), raw); err != nil {
			return fmt.Errorf("store policy of %s: %w", name, err)
		}

		info.HasPolicy = true
		return nil
	})
	return err
}

func GetPolicy(name string) ([]byte, *policy.Document, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, nil, fmt.Errorf("database not initialized")
	}

	stored, err := cachedPolicies.Get(db, policyKey(name), decodeStoredPolicy)
	switch {
	case err == nil:
		return stored.raw, stored.doc, nil
	case errors.Is(err, pebble.ErrNotFound):
		return nil, nil, ErrNoBucketPolicy
	default:
		return nil, nil, fmt.Errorf("load policy of %s: %w", name, err)
	}
}

func decodeStoredPolicy(data []byte) (storedPolicy, error) {
	doc, err := policy.ParseStored(data)
	if err != nil {
		return storedPolicy{}, fmt.Errorf("%w: %v", errStoredPolicyMalformed, err)
	}
	return storedPolicy{raw: append([]byte(nil), data...), doc: doc}, nil
}

func DeletePolicy(name string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	_, err := updateBucketInfoChecked(name, func(info *BucketInfo) error {
		info.HasPolicy = false
		return nil
	})
	if err != nil {
		return err
	}

	return db.Delete(policyKey(name))
}

func PutPublicAccessBlock(name string, cfg PublicAccessBlock) error {
	_, err := updateBucketInfo(name, func(info *BucketInfo) {
		info.PublicAccessBlock = &cfg
	})
	return err
}

func GetPublicAccessBlock(name string) (*PublicAccessBlock, error) {
	info, err := GetBucket(name)
	if err != nil {
		return nil, err
	}

	if info.PublicAccessBlock == nil {
		return nil, ErrNoPublicAccessBlock
	}
	return info.PublicAccessBlock, nil
}

func DeletePublicAccessBlock(name string) error {
	_, err := updateBucketInfo(name, func(info *BucketInfo) {
		info.PublicAccessBlock = nil
	})
	return err
}
