package iam

import (
	"errors"
	"fmt"
	"slices"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/auth"
)

type User struct {
	Name      string   `json:"name"`
	CreatedAt int64    `json:"created_at"`
	Disabled  bool     `json:"disabled"`
	Policies  []string `json:"policies"`
	Groups    []string `json:"groups"`
}

func CreateUser(name string) (*User, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readUser(db, name); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrUserExists, name)
	} else if !errors.Is(err, ErrUserNotFound) {
		return nil, err
	}

	user := &User{Name: name, CreatedAt: nowMilli(), Policies: []string{}, Groups: []string{}}
	if err := putUser(db, user); err != nil {
		return nil, err
	}
	return user, nil
}

func GetUser(name string) (*User, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}
	return readUser(db, name)
}

func ListUsers() ([]User, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}
	return listRecords[User](db, userPrefix)
}

// DeleteUser removes the user from the trust of roles, then deletes its sessions and its access keys. The keys go first so that a failure in
// between leaves a user without keys, never keys without a user.
func DeleteUser(name string) error {
	db, err := store()
	if err != nil {
		return err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readUser(db, name); err != nil {
		return err
	}
	if err := removeUserTrust(db, name); err != nil {
		return fmt.Errorf("remove user %s from role trust: %w", name, err)
	}
	if err := deleteSessionsWhere(db, func(s *Session) bool { return s.Source.Type == SourceUser && s.Source.User == name }); err != nil {
		return fmt.Errorf("delete sessions of user %s: %w", name, err)
	}
	if err := auth.RevokeUserS3Keys(name); err != nil {
		return err
	}
	if err := db.Delete(userKey(name)); err != nil {
		return fmt.Errorf("delete user %s: %w", name, err)
	}
	return nil
}

func SetUserDisabled(name string, disabled bool) (*User, error) {
	return updateUser(name, func(_ *database.PebbleDB, u *User) error {
		u.Disabled = disabled
		return nil
	})
}

func AttachUserPolicy(user, policyName string) (*User, error) {
	return updateUser(user, func(db *database.PebbleDB, u *User) error {
		return attach(db, &u.Policies, policyName)
	})
}

func DetachUserPolicy(user, policyName string) (*User, error) {
	return updateUser(user, func(_ *database.PebbleDB, u *User) error {
		return detach(&u.Policies, policyName)
	})
}

// CreateUserKey issues an access key whose authorization comes from the policies of the user.
func CreateUserKey(name string) (*auth.S3Key, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readUser(db, name); err != nil {
		return nil, err
	}
	return auth.CreateUserS3Key(name)
}

func readUser(db *database.PebbleDB, name string) (*User, error) {
	user, err := readRecord[User](db, userKey(name), ErrUserNotFound)
	if errors.Is(err, ErrUserNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrUserNotFound, name)
	}
	return user, err
}

func putUser(db *database.PebbleDB, user *User) error {
	op, err := putOp(userKey(user.Name), user)
	if err != nil {
		return err
	}
	if err := db.ApplyBatch([]database.BatchOp{op}); err != nil {
		return fmt.Errorf("store user %s: %w", user.Name, err)
	}
	return nil
}

func updateUser(name string, mutate func(*database.PebbleDB, *User) error) (*User, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	user, err := readUser(db, name)
	if err != nil {
		return nil, err
	}
	if err := mutate(db, user); err != nil {
		return nil, err
	}
	if err := putUser(db, user); err != nil {
		return nil, err
	}
	return user, nil
}

func attach(db *database.PebbleDB, names *[]string, policyName string) error {
	if _, err := readPolicy(db, policyName); err != nil {
		return err
	}

	if !slices.Contains(*names, policyName) {
		*names = append(*names, policyName)
	}
	return nil
}

func detach(names *[]string, policyName string) error {
	i := slices.Index(*names, policyName)
	if i < 0 {
		return fmt.Errorf("%w: %s", ErrNotAttached, policyName)
	}

	*names = slices.Delete(*names, i, i+1)
	return nil
}
