package auth

import "errors"

var (
	ErrPermissionRequired = errors.New("at least one permission required")
	ErrInvalidPermission  = errors.New("invalid permission")
)

const (
	PermRead   = "read"
	PermWrite  = "write"
	PermDelete = "delete"
	PermAdmin  = "admin"

	PermReplication = "replication"
)

func hasPerm(perms []string, want string) bool {
	for _, p := range perms {
		if p == want || p == PermAdmin {
			return true
		}
	}
	return false
}
