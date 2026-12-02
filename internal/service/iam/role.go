package iam

import (
	"errors"
	"fmt"
	"slices"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/oidc"
)

const (
	TrustTypeUser = "user"
	TrustTypeOIDC = "oidc"

	DefaultSessionSeconds = 3600
	MinSessionSeconds     = 900
	MaxSessionSeconds     = 43200

	maxTrustEntries   = 32
	maxTrustClaims    = 16
	maxClaimValues    = 32
	maxClaimValueSize = 256
)

var (
	ErrRoleNotFound    = errors.New("role not found")
	ErrRoleExists      = errors.New("role already exists")
	ErrInvalidTrust    = errors.New("invalid trust")
	ErrInvalidDuration = errors.New("invalid session duration")
)

// Role is what a session assumes: identity policies, a ceiling on the session length, and the
// trust that says who may assume it. A role without trust entries cannot be assumed.
type Role struct {
	Name              string       `json:"name"`
	CreatedAt         int64        `json:"created_at"`
	Policies          []string     `json:"policies"`
	MaxSessionSeconds int          `json:"max_session_seconds"`
	Trust             []TrustEntry `json:"trust"`
}

// TrustEntry names one party allowed to assume a role: an IAM user, or the web identities of an
// OIDC provider whose claims match. Every listed claim must match one of its allowed values.
type TrustEntry struct {
	Type     string              `json:"type"`
	Name     string              `json:"name,omitempty"`
	Provider string              `json:"provider,omitempty"`
	Claims   map[string][]string `json:"claims,omitempty"`
}

func CreateRole(name string, maxSessionSeconds int) (*Role, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	if maxSessionSeconds == 0 {
		maxSessionSeconds = DefaultSessionSeconds
	}
	if err := ValidateSessionSeconds(maxSessionSeconds); err != nil {
		return nil, err
	}
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readRole(db, name); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrRoleExists, name)
	} else if !errors.Is(err, ErrRoleNotFound) {
		return nil, err
	}

	role := &Role{Name: name, CreatedAt: nowMilli(), Policies: []string{}, MaxSessionSeconds: maxSessionSeconds, Trust: []TrustEntry{}}
	if err := putRole(db, role); err != nil {
		return nil, err
	}
	return role, nil
}

// ValidateSessionSeconds checks a session length against the bounds every role and request share.
func ValidateSessionSeconds(seconds int) error {
	if seconds < MinSessionSeconds || seconds > MaxSessionSeconds {
		return fmt.Errorf("%w: %d seconds, use %d to %d", ErrInvalidDuration, seconds, MinSessionSeconds, MaxSessionSeconds)
	}
	return nil
}

func GetRole(name string) (*Role, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}
	return readRole(db, name)
}

func ListRoles() ([]Role, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}
	return listRecords[Role](db, rolePrefix)
}

// DeleteRole removes the role and its live sessions. The sessions go first so that a failure in
// between leaves a role without sessions, never sessions without a role.
func DeleteRole(name string) error {
	db, err := store()
	if err != nil {
		return err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readRole(db, name); err != nil {
		return err
	}
	if err := deleteSessionsWhere(db, func(s *Session) bool { return s.Role == name }); err != nil {
		return fmt.Errorf("delete sessions of role %s: %w", name, err)
	}
	if err := db.Delete(roleKey(name)); err != nil {
		return fmt.Errorf("delete role %s: %w", name, err)
	}
	return nil
}

// removeUserTrust strips a user from the trust of every role, so that a user created later under the
// same name does not inherit it. The caller holds writeMu.
func removeUserTrust(db *database.PebbleDB, user string) error {
	roles, err := listRecords[Role](db, rolePrefix)
	if err != nil {
		return err
	}

	for i := range roles {
		role := &roles[i]
		kept := slices.DeleteFunc(slices.Clone(role.Trust), func(e TrustEntry) bool {
			return e.Type == TrustTypeUser && e.Name == user
		})
		if len(kept) == len(role.Trust) {
			continue
		}

		role.Trust = kept
		if err := putRole(db, role); err != nil {
			return err
		}
	}
	return nil
}

func AttachRolePolicy(role, policyName string) (*Role, error) {
	return updateRole(role, func(db *database.PebbleDB, r *Role) error {
		return attach(db, &r.Policies, policyName)
	})
}

func DetachRolePolicy(role, policyName string) (*Role, error) {
	return updateRole(role, func(_ *database.PebbleDB, r *Role) error {
		return detach(&r.Policies, policyName)
	})
}

// SetRoleTrust replaces the whole trust list of a role.
func SetRoleTrust(role string, trust []TrustEntry) (*Role, error) {
	if err := validateTrust(trust); err != nil {
		return nil, err
	}

	return updateRole(role, func(_ *database.PebbleDB, r *Role) error {
		r.Trust = slices.Clone(trust)
		if r.Trust == nil {
			r.Trust = []TrustEntry{}
		}
		return nil
	})
}

// TrustsUser reports whether the IAM user may assume the role.
func (r *Role) TrustsUser(user string) bool {
	return slices.ContainsFunc(r.Trust, func(e TrustEntry) bool {
		return e.Type == TrustTypeUser && e.Name == user
	})
}

// MatchWebIdentity reports whether a verified token of the provider may assume the role, and
// returns the claims that decided it. Values are compared exactly: there are no wildcards.
func (r *Role) MatchWebIdentity(provider string, claims map[string]any) (map[string][]string, bool) {
	for _, entry := range r.Trust {
		if entry.Type != TrustTypeOIDC || entry.Provider != provider {
			continue
		}
		if matched, ok := entry.matchClaims(claims); ok {
			return matched, true
		}
	}
	return nil, false
}

// TrustedProviders lists the providers named by the trust entries, without duplicates.
func (r *Role) TrustedProviders() []string {
	var providers []string
	for _, entry := range r.Trust {
		if entry.Type == TrustTypeOIDC && !slices.Contains(providers, entry.Provider) {
			providers = append(providers, entry.Provider)
		}
	}
	return providers
}

func (e TrustEntry) matchClaims(claims map[string]any) (map[string][]string, bool) {
	if len(e.Claims) == 0 {
		return nil, false
	}

	matched := make(map[string][]string, len(e.Claims))
	for name, allowed := range e.Claims {
		present := oidc.ClaimValues(claims, name)
		if !slices.ContainsFunc(present, func(v string) bool { return slices.Contains(allowed, v) }) {
			return nil, false
		}
		matched[name] = present
	}
	return matched, true
}

func validateTrust(entries []TrustEntry) error {
	if len(entries) > maxTrustEntries {
		return fmt.Errorf("%w: at most %d entries", ErrInvalidTrust, maxTrustEntries)
	}

	for i, entry := range entries {
		var err error
		switch entry.Type {
		case TrustTypeUser:
			err = validateUserTrust(entry)
		case TrustTypeOIDC:
			err = validateOIDCTrust(entry)
		default:
			err = fmt.Errorf("type %q is not %q or %q", entry.Type, TrustTypeUser, TrustTypeOIDC)
		}
		if err != nil {
			return fmt.Errorf("%w: entry %d: %w", ErrInvalidTrust, i, err)
		}
	}
	return nil
}

func validateUserTrust(entry TrustEntry) error {
	if err := validateName(entry.Name); err != nil {
		return err
	}
	if entry.Provider != "" || len(entry.Claims) > 0 {
		return errors.New("a user entry has no provider or claims")
	}
	return nil
}

func validateOIDCTrust(entry TrustEntry) error {
	if err := validateName(entry.Provider); err != nil {
		return fmt.Errorf("provider: %w", err)
	}
	if entry.Name != "" {
		return errors.New("an oidc entry has no name")
	}
	if len(entry.Claims) == 0 {
		return errors.New("an oidc entry needs at least one claim, such as sub, email or groups: without one it trusts every token of the provider")
	}
	if len(entry.Claims) > maxTrustClaims {
		return fmt.Errorf("at most %d claims", maxTrustClaims)
	}

	for claim, values := range entry.Claims {
		if claim == "" {
			return errors.New("a claim name is empty")
		}
		if len(values) == 0 || len(values) > maxClaimValues {
			return fmt.Errorf("claim %q needs 1 to %d values", claim, maxClaimValues)
		}
		for _, value := range values {
			if value == "" || len(value) > maxClaimValueSize {
				return fmt.Errorf("claim %q has an empty or oversized value", claim)
			}
		}
	}
	return nil
}

func readRole(db *database.PebbleDB, name string) (*Role, error) {
	role, err := readRecord[Role](db, roleKey(name), ErrRoleNotFound)
	if errors.Is(err, ErrRoleNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrRoleNotFound, name)
	}
	return role, err
}

func putRole(db *database.PebbleDB, role *Role) error {
	op, err := putOp(roleKey(role.Name), role)
	if err != nil {
		return err
	}
	if err := db.ApplyBatch([]database.BatchOp{op}); err != nil {
		return fmt.Errorf("store role %s: %w", role.Name, err)
	}
	return nil
}

func updateRole(name string, mutate func(*database.PebbleDB, *Role) error) (*Role, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	role, err := readRole(db, name)
	if err != nil {
		return nil, err
	}
	if err := mutate(db, role); err != nil {
		return nil, err
	}
	if err := putRole(db, role); err != nil {
		return nil, err
	}
	return role, nil
}

var cachedRoles = database.NewRecordCache[*Role]()

func cachedRole(db *database.PebbleDB, name string) (*Role, error) {
	role, err := cachedRoles.Get(db, roleKey(name), decodeRole)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrRoleNotFound, name)
	}
	if err != nil {
		return nil, fmt.Errorf("load role %s: %w", name, err)
	}
	return role, nil
}
