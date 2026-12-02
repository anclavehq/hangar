package iam

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/policy"
)

type Policy struct {
	Name      string          `json:"name"`
	CreatedAt int64           `json:"created_at"`
	Document  json.RawMessage `json:"document"`
}

type parsedPolicy struct {
	doc *policy.Document
}

func CreatePolicy(name string, document []byte) (*Policy, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if _, err := policy.ParseIdentity(document); err != nil {
		return nil, err
	}
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readPolicy(db, name); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrPolicyExists, name)
	} else if !errors.Is(err, ErrPolicyNotFound) {
		return nil, err
	}

	created := &Policy{Name: name, CreatedAt: nowMilli(), Document: slices.Clone(document)}
	op, err := putOp(policyKey(name), created)
	if err != nil {
		return nil, err
	}
	if err := db.ApplyBatch([]database.BatchOp{op}); err != nil {
		return nil, fmt.Errorf("store policy %s: %w", name, err)
	}
	return created, nil
}

func UpdatePolicy(name string, document []byte) (*Policy, error) {
	if _, err := policy.ParseIdentity(document); err != nil {
		return nil, err
	}
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	current, err := readPolicy(db, name)
	if err != nil {
		return nil, err
	}

	updated := &Policy{Name: name, CreatedAt: current.CreatedAt, Document: slices.Clone(document)}
	op, err := putOp(policyKey(name), updated)
	if err != nil {
		return nil, err
	}
	if err := db.ApplyBatch([]database.BatchOp{op}); err != nil {
		return nil, fmt.Errorf("store policy %s: %w", name, err)
	}
	return updated, nil
}

func GetPolicy(name string) (*Policy, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}
	return readPolicy(db, name)
}

func ListPolicies() ([]Policy, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}
	return listRecords[Policy](db, policyPrefix)
}

// DeletePolicy refuses a policy that a user, a group or a role still carries: dropping it would
// silently widen or narrow what they can do.
func DeletePolicy(name string) error {
	db, err := store()
	if err != nil {
		return err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readPolicy(db, name); err != nil {
		return err
	}
	if err := checkNotAttached(db, name); err != nil {
		return err
	}
	if err := db.Delete(policyKey(name)); err != nil {
		return fmt.Errorf("delete policy %s: %w", name, err)
	}
	return nil
}

func checkNotAttached(db *database.PebbleDB, name string) error {
	users, err := listRecords[User](db, userPrefix)
	if err != nil {
		return err
	}
	for _, u := range users {
		if slices.Contains(u.Policies, name) {
			return fmt.Errorf("%w: policy %s is attached to user %s", ErrPolicyInUse, name, u.Name)
		}
	}

	groups, err := listRecords[storedGroup](db, groupPrefix)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if slices.Contains(g.Policies, name) {
			return fmt.Errorf("%w: policy %s is attached to group %s", ErrPolicyInUse, name, g.Name)
		}
	}

	roles, err := listRecords[Role](db, rolePrefix)
	if err != nil {
		return err
	}
	for _, r := range roles {
		if slices.Contains(r.Policies, name) {
			return fmt.Errorf("%w: policy %s is attached to role %s", ErrPolicyInUse, name, r.Name)
		}
	}
	return nil
}

func readPolicy(db *database.PebbleDB, name string) (*Policy, error) {
	found, err := readRecord[Policy](db, policyKey(name), ErrPolicyNotFound)
	if errors.Is(err, ErrPolicyNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrPolicyNotFound, name)
	}
	return found, err
}

var (
	cachedUsers    = database.NewRecordCache[*User]()
	cachedGroups   = database.NewRecordCache[*storedGroup]()
	cachedPolicies = database.NewRecordCache[parsedPolicy]()
)

func cachedPolicy(db *database.PebbleDB, name string) (*policy.Document, error) {
	parsed, err := cachedPolicies.Get(db, policyKey(name), decodePolicy)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrPolicyNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("load policy %s: %w", name, err)
	}
	return parsed.doc, nil
}

func decodePolicy(raw []byte) (parsedPolicy, error) {
	var stored Policy
	if err := json.Unmarshal(raw, &stored); err != nil {
		return parsedPolicy{}, fmt.Errorf("decode: %w", err)
	}

	doc, err := policy.ParseIdentity(stored.Document)
	if err != nil {
		return parsedPolicy{}, fmt.Errorf("stored policy %s: %w", stored.Name, err)
	}
	return parsedPolicy{doc: doc}, nil
}
