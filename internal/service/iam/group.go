package iam

import (
	"errors"
	"fmt"
	"slices"

	"github.com/anclavehq/hangar/internal/database"
)

type Group struct {
	Name      string   `json:"name"`
	CreatedAt int64    `json:"created_at"`
	Policies  []string `json:"policies"`
	Members   []string `json:"members"`
}

// storedGroup omits the members: they live in User.Groups, the single source of truth, so a
// request resolves the groups of a user without scanning every group.
type storedGroup struct {
	Name      string   `json:"name"`
	CreatedAt int64    `json:"created_at"`
	Policies  []string `json:"policies"`
}

func CreateGroup(name string) (*Group, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readGroup(db, name); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrGroupExists, name)
	} else if !errors.Is(err, ErrGroupNotFound) {
		return nil, err
	}

	stored := &storedGroup{Name: name, CreatedAt: nowMilli(), Policies: []string{}}
	if err := putGroup(db, stored); err != nil {
		return nil, err
	}
	return &Group{Name: name, CreatedAt: stored.CreatedAt, Policies: stored.Policies, Members: []string{}}, nil
}

func GetGroup(name string) (*Group, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	stored, err := readGroup(db, name)
	if err != nil {
		return nil, err
	}

	users, err := listRecords[User](db, userPrefix)
	if err != nil {
		return nil, err
	}
	return withMembers(stored, users), nil
}

func ListGroups() ([]Group, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	stored, err := listRecords[storedGroup](db, groupPrefix)
	if err != nil {
		return nil, err
	}
	users, err := listRecords[User](db, userPrefix)
	if err != nil {
		return nil, err
	}

	groups := make([]Group, 0, len(stored))
	for i := range stored {
		groups = append(groups, *withMembers(&stored[i], users))
	}
	return groups, nil
}

func DeleteGroup(name string) error {
	db, err := store()
	if err != nil {
		return err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readGroup(db, name); err != nil {
		return err
	}

	users, err := listRecords[User](db, userPrefix)
	if err != nil {
		return err
	}

	ops := []database.BatchOp{{Key: groupKey(name), Delete: true}}
	for i := range users {
		index := slices.Index(users[i].Groups, name)
		if index < 0 {
			continue
		}

		users[i].Groups = slices.Delete(users[i].Groups, index, index+1)
		op, err := putOp(userKey(users[i].Name), &users[i])
		if err != nil {
			return err
		}
		ops = append(ops, op)
	}

	if err := db.ApplyBatch(ops); err != nil {
		return fmt.Errorf("delete group %s: %w", name, err)
	}
	return nil
}

func AddGroupMember(group, user string) (*Group, error) {
	if err := changeMembership(group, user, func(u *User) error {
		if !slices.Contains(u.Groups, group) {
			u.Groups = append(u.Groups, group)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return GetGroup(group)
}

func RemoveGroupMember(group, user string) (*Group, error) {
	if err := changeMembership(group, user, func(u *User) error {
		index := slices.Index(u.Groups, group)
		if index < 0 {
			return fmt.Errorf("%w: %s in %s", ErrNotMember, user, group)
		}
		u.Groups = slices.Delete(u.Groups, index, index+1)
		return nil
	}); err != nil {
		return nil, err
	}
	return GetGroup(group)
}

func AttachGroupPolicy(group, policyName string) (*Group, error) {
	if err := updateGroup(group, func(db *database.PebbleDB, g *storedGroup) error {
		return attach(db, &g.Policies, policyName)
	}); err != nil {
		return nil, err
	}
	return GetGroup(group)
}

func DetachGroupPolicy(group, policyName string) (*Group, error) {
	if err := updateGroup(group, func(_ *database.PebbleDB, g *storedGroup) error {
		return detach(&g.Policies, policyName)
	}); err != nil {
		return nil, err
	}
	return GetGroup(group)
}

func changeMembership(group, user string, mutate func(*User) error) error {
	db, err := store()
	if err != nil {
		return err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readGroup(db, group); err != nil {
		return err
	}
	u, err := readUser(db, user)
	if err != nil {
		return err
	}
	if err := mutate(u); err != nil {
		return err
	}
	return putUser(db, u)
}

func updateGroup(name string, mutate func(*database.PebbleDB, *storedGroup) error) error {
	db, err := store()
	if err != nil {
		return err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	stored, err := readGroup(db, name)
	if err != nil {
		return err
	}
	if err := mutate(db, stored); err != nil {
		return err
	}
	return putGroup(db, stored)
}

func readGroup(db *database.PebbleDB, name string) (*storedGroup, error) {
	group, err := readRecord[storedGroup](db, groupKey(name), ErrGroupNotFound)
	if errors.Is(err, ErrGroupNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrGroupNotFound, name)
	}
	return group, err
}

func putGroup(db *database.PebbleDB, group *storedGroup) error {
	op, err := putOp(groupKey(group.Name), group)
	if err != nil {
		return err
	}
	if err := db.ApplyBatch([]database.BatchOp{op}); err != nil {
		return fmt.Errorf("store group %s: %w", group.Name, err)
	}
	return nil
}

func withMembers(stored *storedGroup, users []User) *Group {
	members := []string{}
	for _, u := range users {
		if slices.Contains(u.Groups, stored.Name) {
			members = append(members, u.Name)
		}
	}
	return &Group{Name: stored.Name, CreatedAt: stored.CreatedAt, Policies: stored.Policies, Members: members}
}
