package iam

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/policy"
)

// Identity is a user or a session resolved for one request: the policy documents of the user and
// of every group it belongs to, or of the role of the session. The documents are shared and
// read-only.
type Identity struct {
	User    string
	Role    string
	Session string

	docs []*policy.Document

	// sessionDoc narrows a session to the intersection of the role policies and this document.
	sessionDoc *policy.Document
}

// Resolve loads the identity of a user. Any failure, including a policy that no longer parses,
// is an error: callers must deny the request rather than fall back to a narrower set of
// policies, which could drop a Deny.
func Resolve(name string) (*Identity, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	user, err := cachedUsers.Get(db, userKey(name), decodeUser)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrUserNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("load user %s: %w", name, err)
	}
	if user.Disabled {
		return nil, fmt.Errorf("%w: %s", ErrUserDisabled, name)
	}

	identity := &Identity{User: name}
	if err := identity.addPolicies(db, user.Policies); err != nil {
		return nil, err
	}

	for _, groupName := range user.Groups {
		group, err := cachedGroups.Get(db, groupKey(groupName), decodeGroup)
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", ErrGroupNotFound, groupName)
		}
		if err != nil {
			return nil, fmt.Errorf("load group %s: %w", groupName, err)
		}
		if err := identity.addPolicies(db, group.Policies); err != nil {
			return nil, err
		}
	}
	return identity, nil
}

func (i *Identity) addPolicies(db *database.PebbleDB, names []string) error {
	for _, name := range names {
		doc, err := cachedPolicy(db, name)
		if err != nil {
			return err
		}
		i.docs = append(i.docs, doc)
	}
	return nil
}

// Evaluate applies the identity policies: an explicit Deny in any of them wins over every Allow.
// A session policy only narrows: it can add a Deny, and an Allow from the role stands only when the
// session policy allows the request too.
func (i *Identity) Evaluate(r policy.Request) policy.Decision {
	decision := policy.NotApplicable
	for _, doc := range i.docs {
		switch doc.Evaluate(r) {
		case policy.Denied:
			return policy.Denied
		case policy.Allowed:
			decision = policy.Allowed
		}
	}
	if i.sessionDoc == nil {
		return decision
	}

	switch i.sessionDoc.Evaluate(r) {
	case policy.Denied:
		return policy.Denied
	case policy.Allowed:
		return decision
	}
	return policy.NotApplicable
}

func decodeUser(raw []byte) (*User, error) {
	var user User
	if err := json.Unmarshal(raw, &user); err != nil {
		return nil, fmt.Errorf("decode user: %w", err)
	}
	return &user, nil
}

func decodeRole(raw []byte) (*Role, error) {
	var role Role
	if err := json.Unmarshal(raw, &role); err != nil {
		return nil, fmt.Errorf("decode role: %w", err)
	}
	return &role, nil
}

func decodeGroup(raw []byte) (*storedGroup, error) {
	var group storedGroup
	if err := json.Unmarshal(raw, &group); err != nil {
		return nil, fmt.Errorf("decode group: %w", err)
	}
	return &group, nil
}
