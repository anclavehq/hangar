package bucket

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

var ErrOwnershipControlsNotFound = errors.New("ownership controls not found")

const (
	OwnershipBucketOwnerEnforced  = "BucketOwnerEnforced"
	OwnershipBucketOwnerPreferred = "BucketOwnerPreferred"
	OwnershipObjectWriter         = "ObjectWriter"
)

type OwnershipControls struct {
	ObjectOwnership string `json:"object_ownership"`
}

func ownershipKey(bucket string) []byte {
	return []byte("ownership:" + bucket)
}

func ValidateOwnershipControls(controls OwnershipControls) error {
	switch controls.ObjectOwnership {
	case OwnershipBucketOwnerEnforced, OwnershipBucketOwnerPreferred, OwnershipObjectWriter:
		return nil
	}
	return fmt.Errorf("%w: unsupported object ownership %q", ErrInvalidArgument, controls.ObjectOwnership)
}

func PutOwnershipControls(bucket string, controls OwnershipControls) error {
	if err := ValidateOwnershipControls(controls); err != nil {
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

	data, err := json.Marshal(controls)
	if err != nil {
		return fmt.Errorf("marshal ownership controls: %w", err)
	}
	return db.Put(ownershipKey(bucket), data)
}

func GetOwnershipControls(bucket string) (OwnershipControls, error) {
	db := database.LocalStore()
	if db == nil {
		return OwnershipControls{}, fmt.Errorf("database not initialized")
	}

	data, err := db.Get(ownershipKey(bucket))
	if errors.Is(err, pebble.ErrNotFound) {
		return OwnershipControls{}, ErrOwnershipControlsNotFound
	}
	if err != nil {
		return OwnershipControls{}, fmt.Errorf("get ownership controls of bucket %s: %w", bucket, err)
	}

	var controls OwnershipControls
	if err := json.Unmarshal(data, &controls); err != nil {
		return OwnershipControls{}, fmt.Errorf("unmarshal ownership controls of bucket %s: %w", bucket, err)
	}
	return controls, nil
}

func DeleteOwnershipControls(bucket string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	return db.Delete(ownershipKey(bucket))
}
