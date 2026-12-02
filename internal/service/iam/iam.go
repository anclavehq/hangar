package iam

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

const (
	userPrefix    = "iamuser:"
	groupPrefix   = "iamgroup:"
	policyPrefix  = "iampolicy:"
	rolePrefix    = "iamrole:"
	sessionPrefix = "iamsession:"

	maxNameLen = 64
)

var (
	ErrInvalidName = errors.New("invalid name: use 1-64 characters among letters, digits and + = , . @ _ -")

	ErrUserNotFound   = errors.New("user not found")
	ErrUserExists     = errors.New("user already exists")
	ErrUserDisabled   = errors.New("user is disabled")
	ErrGroupNotFound  = errors.New("group not found")
	ErrGroupExists    = errors.New("group already exists")
	ErrPolicyNotFound = errors.New("policy not found")
	ErrPolicyExists   = errors.New("policy already exists")
	ErrPolicyInUse    = errors.New("policy is still attached")
	ErrNotAttached    = errors.New("policy is not attached")
	ErrNotMember      = errors.New("user is not a member of the group")
)

// writeMu serializes every write so read-modify-write updates and the user-to-group mirror
// stay consistent; reads on the request path take no lock.
var writeMu sync.Mutex

// ValidName reports whether a name is acceptable for a user, group, policy or role.
func ValidName(name string) bool {
	return validateName(name) == nil
}

func validateName(name string) error {
	if name == "" || len(name) > maxNameLen {
		return ErrInvalidName
	}
	for i := 0; i < len(name); i++ {
		if !isNameByte(name[i]) {
			return ErrInvalidName
		}
	}
	return nil
}

func isNameByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	}
	switch b {
	case '+', '=', ',', '.', '@', '_', '-':
		return true
	}
	return false
}

func store() (*database.PebbleDB, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	return db, nil
}

func nowMilli() int64 {
	return time.Now().UnixMilli()
}

func userKey(name string) []byte   { return []byte(userPrefix + name) }
func groupKey(name string) []byte  { return []byte(groupPrefix + name) }
func policyKey(name string) []byte { return []byte(policyPrefix + name) }
func roleKey(name string) []byte   { return []byte(rolePrefix + name) }
func sessionKey(id string) []byte  { return []byte(sessionPrefix + id) }

func readRecord[T any](db *database.PebbleDB, key []byte, notFound error) (*T, error) {
	raw, err := db.Get(key)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}

	var record T
	if err := json.Unmarshal(raw, &record); err != nil {
		return nil, fmt.Errorf("decode %s: %w", key, err)
	}
	return &record, nil
}

func putOp[T any](key []byte, record *T) (database.BatchOp, error) {
	data, err := json.Marshal(record)
	if err != nil {
		return database.BatchOp{}, fmt.Errorf("encode %s: %w", key, err)
	}
	return database.BatchOp{Key: key, Value: data}, nil
}

func listRecords[T any](db *database.PebbleDB, prefix string) ([]T, error) {
	iter, err := db.NewIteratorWithPrefix([]byte(prefix))
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", prefix, err)
	}
	defer iter.Close()

	records := []T{}
	for iter.First(); iter.Valid(); iter.Next() {
		var record T
		if err := json.Unmarshal(iter.Value(), &record); err != nil {
			return nil, fmt.Errorf("decode %s: %w", iter.Key(), err)
		}
		records = append(records, record)
	}
	if err := iter.Error(); err != nil {
		return nil, fmt.Errorf("list %s: %w", prefix, err)
	}
	return records, nil
}
