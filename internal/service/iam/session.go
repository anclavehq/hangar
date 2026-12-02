package iam

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/policy"
)

const (
	SourceUser = "user"
	SourceOIDC = "oidc"

	// MaxSessionsPerRole bounds the live sessions of one role, so that one valid credential cannot
	// mint sessions without limit: every session is replicated.
	MaxSessionsPerRole = 1000

	sessionKeyIDRandomBytes = 10
	roleTagLength           = 4
	sessionTokenBytes       = 32
)

var (
	ErrSessionNotFound = errors.New("session not found")
	ErrSessionInvalid  = errors.New("session is no longer valid")
	ErrSessionLimit    = errors.New("too many live sessions for the role")
)

// Session is a temporary credential issued by STS. The secret is stored wrapped like the secret
// of an access key; the session token only as a hash.
type Session struct {
	AccessKeyID   string        `json:"access_key_id"`
	SecretKey     string        `json:"secret_key"`
	SecretWrapped bool          `json:"secret_wrapped,omitempty"`
	TokenHash     string        `json:"token_hash"`
	Role          string        `json:"role"`
	SessionName   string        `json:"session_name"`
	Policy        string        `json:"policy,omitempty"`
	Source        SessionSource `json:"source"`
	CreatedAt     int64         `json:"created_at"`
	ExpiresAt     int64         `json:"expires_at"`
}

// SessionSource records who obtained the session, for audit and for invalidation.
type SessionSource struct {
	Type     string              `json:"type"`
	User     string              `json:"user,omitempty"`
	Provider string              `json:"provider,omitempty"`
	Subject  string              `json:"subject,omitempty"`
	Claims   map[string][]string `json:"claims,omitempty"`
}

// SessionInfo is what an operator sees of a session: never a secret or a token.
type SessionInfo struct {
	AccessKeyID string        `json:"access_key_id"`
	Role        string        `json:"role"`
	SessionName string        `json:"session_name"`
	Source      SessionSource `json:"source"`
	CreatedAt   int64         `json:"created_at"`
	ExpiresAt   int64         `json:"expires_at"`
}

type NewSession struct {
	Role        string
	SessionName string
	Policy      []byte
	Source      SessionSource
	Now         time.Time
	Duration    time.Duration
}

// IssuedSession is the only time the secret and the token are visible.
type IssuedSession struct {
	AccessKeyID string
	SecretKey   string
	Token       string
	ExpiresAt   time.Time
}

// ActiveSession is a stored session with its secret open, shared and read-only.
type ActiveSession struct {
	Session
	secret string
	doc    *policy.Document
}

func (s *ActiveSession) Secret() string {
	return s.secret
}

func (s *ActiveSession) Expired(now time.Time) bool {
	return now.UnixMilli() >= s.ExpiresAt
}

// CheckToken compares the presented token with the stored hash in constant time.
func (s *ActiveSession) CheckToken(token string) bool {
	presented := hashToken(token)
	return subtle.ConstantTimeCompare([]byte(presented), []byte(s.TokenHash)) == 1
}

// CreateSession stores a new session. The caller has checked the trust that allows it; the role
// must still exist and have room for one more live session when the session is stored.
func CreateSession(p NewSession) (*IssuedSession, error) {
	if len(p.Policy) > 0 {
		if _, err := policy.ParseIdentity(p.Policy); err != nil {
			return nil, err
		}
	}
	db, err := store()
	if err != nil {
		return nil, err
	}

	issued, session, err := newSession(p)
	if err != nil {
		return nil, err
	}

	op, err := putOp(sessionKey(session.AccessKeyID), session)
	if err != nil {
		return nil, err
	}

	writeMu.Lock()
	defer writeMu.Unlock()

	if _, err := readRole(db, p.Role); err != nil {
		return nil, err
	}
	if err := checkSessionRoom(db, p.Role, p.Now); err != nil {
		return nil, err
	}
	if err := db.ApplyBatch([]database.BatchOp{op}); err != nil {
		return nil, fmt.Errorf("store session of role %s: %w", p.Role, err)
	}

	sweeper.sessionsExist()
	return issued, nil
}

func checkSessionRoom(db *database.PebbleDB, role string, now time.Time) error {
	sessions, err := listRecords[Session](db, sessionPrefix+sessionKeyIDPrefix(role))
	if err != nil {
		return err
	}

	live := 0
	for _, s := range sessions {
		if s.Role == role && s.ExpiresAt > now.UnixMilli() {
			live++
		}
	}
	if live >= MaxSessionsPerRole {
		return fmt.Errorf("%w: role %s has %d", ErrSessionLimit, role, live)
	}
	return nil
}

func newSession(p NewSession) (*IssuedSession, *Session, error) {
	keyID, err := newSessionKeyID(p.Role)
	if err != nil {
		return nil, nil, err
	}
	secret, err := auth.GenerateSecretKey()
	if err != nil {
		return nil, nil, fmt.Errorf("generate session secret: %w", err)
	}
	token, err := newSessionToken()
	if err != nil {
		return nil, nil, err
	}

	storedSecret, wrapped, err := auth.SealSecret(secret)
	if err != nil {
		return nil, nil, fmt.Errorf("seal session secret: %w", err)
	}
	expiresAt := p.Now.Add(p.Duration)

	session := &Session{
		AccessKeyID:   keyID,
		SecretKey:     storedSecret,
		SecretWrapped: wrapped,
		TokenHash:     hashToken(token),
		Role:          p.Role,
		SessionName:   p.SessionName,
		Policy:        string(p.Policy),
		Source:        p.Source,
		CreatedAt:     p.Now.UnixMilli(),
		ExpiresAt:     expiresAt.UnixMilli(),
	}
	return &IssuedSession{AccessKeyID: keyID, SecretKey: secret, Token: token, ExpiresAt: expiresAt}, session, nil
}

// sessionKeyIDPrefix starts the access key ID of every session of a role, so that the sessions of
// one role are found with a prefix scan instead of decoding every session of the store.
func sessionKeyIDPrefix(role string) string {
	sum := sha256.Sum256([]byte(role))
	return auth.SessionKeyPrefix + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])[:roleTagLength]
}

func newSessionKeyID(role string) (string, error) {
	raw := make([]byte, sessionKeyIDRandomBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate session access key id: %w", err)
	}
	return sessionKeyIDPrefix(role) + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw), nil
}

func newSessionToken() (string, error) {
	raw := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawStdEncoding.EncodeToString(sum[:])
}

// LookupSession loads a session by access key ID, expired or not: the caller decides with its own
// clock, after the signature of the request has been verified.
func LookupSession(accessKeyID string) (*ActiveSession, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	session, err := cachedSessions.Get(db, sessionKey(accessKeyID), decodeSession)
	if errors.Is(err, pebble.ErrNotFound) {
		return nil, ErrSessionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load session %s: %w", accessKeyID, err)
	}
	return session, nil
}

func decodeSession(raw []byte) (*ActiveSession, error) {
	active := &ActiveSession{}
	if err := json.Unmarshal(raw, &active.Session); err != nil {
		return nil, fmt.Errorf("decode session: %w", err)
	}

	active.secret = active.SecretKey
	if active.SecretWrapped {
		plain, err := auth.OpenSecret(active.SecretKey)
		if err != nil {
			return nil, fmt.Errorf("open secret of session %s: %w", active.AccessKeyID, err)
		}
		active.secret = plain
	}
	active.SecretKey, active.SecretWrapped = "", false

	if active.Policy != "" {
		doc, err := policy.ParseIdentity([]byte(active.Policy))
		if err != nil {
			return nil, fmt.Errorf("session policy of %s: %w", active.AccessKeyID, err)
		}
		active.doc = doc
	}
	return active, nil
}

var cachedSessions = database.NewRecordCache[*ActiveSession]()

// ResolveSession loads the identity of a session: the policies of its role narrowed by its session
// policy. It fails closed when the role is gone or, for a session obtained by a user, when that
// user is gone or disabled.
func ResolveSession(accessKeyID string) (*Identity, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	session, err := LookupSession(accessKeyID)
	if err != nil {
		return nil, err
	}
	if err := checkSessionSource(db, session.Source); err != nil {
		return nil, err
	}

	role, err := cachedRole(db, session.Role)
	if err != nil {
		return nil, err
	}

	identity := &Identity{Role: role.Name, Session: session.SessionName, sessionDoc: session.doc}
	if err := identity.addPolicies(db, role.Policies); err != nil {
		return nil, err
	}
	return identity, nil
}

func checkSessionSource(db *database.PebbleDB, source SessionSource) error {
	if source.Type != SourceUser {
		return nil
	}

	user, err := cachedUsers.Get(db, userKey(source.User), decodeUser)
	if errors.Is(err, pebble.ErrNotFound) {
		return fmt.Errorf("%w: user %s no longer exists", ErrSessionInvalid, source.User)
	}
	if err != nil {
		return fmt.Errorf("load user %s: %w", source.User, err)
	}
	if user.Disabled {
		return fmt.Errorf("%w: user %s is disabled", ErrSessionInvalid, source.User)
	}
	return nil
}

func ListSessions() ([]SessionInfo, error) {
	db, err := store()
	if err != nil {
		return nil, err
	}

	sessions, err := listRecords[Session](db, sessionPrefix)
	if err != nil {
		return nil, err
	}

	infos := make([]SessionInfo, len(sessions))
	for i, s := range sessions {
		infos[i] = SessionInfo{AccessKeyID: s.AccessKeyID, Role: s.Role, SessionName: s.SessionName, Source: s.Source, CreatedAt: s.CreatedAt, ExpiresAt: s.ExpiresAt}
	}
	slices.SortFunc(infos, func(a, b SessionInfo) int { return cmp.Compare(a.CreatedAt, b.CreatedAt) })
	return infos, nil
}

func RevokeSession(accessKeyID string) error {
	db, err := store()
	if err != nil {
		return err
	}

	exists, err := db.Exist(sessionKey(accessKeyID))
	if err != nil {
		return fmt.Errorf("look up session %s: %w", accessKeyID, err)
	}
	if !exists {
		return fmt.Errorf("%w: %s", ErrSessionNotFound, accessKeyID)
	}
	if err := db.Delete(sessionKey(accessKeyID)); err != nil {
		return fmt.Errorf("revoke session %s: %w", accessKeyID, err)
	}
	return nil
}

// DeleteSession drops a session found expired or invalid while serving a request.
func DeleteSession(accessKeyID string) error {
	db, err := store()
	if err != nil {
		return err
	}
	return db.Delete(sessionKey(accessKeyID))
}

func deleteSessionsWhere(db *database.PebbleDB, match func(*Session) bool) error {
	sessions, err := listRecords[Session](db, sessionPrefix)
	if err != nil {
		return err
	}

	var deletions []database.BatchOp
	for i := range sessions {
		if match(&sessions[i]) {
			deletions = append(deletions, database.BatchOp{Key: sessionKey(sessions[i].AccessKeyID), Delete: true})
		}
	}
	if len(deletions) == 0 {
		return nil
	}
	return db.ApplyBatch(deletions)
}
