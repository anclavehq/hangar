package iam

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/idleticker"
	"github.com/anclavehq/hangar/internal/service/auth"
)

var sessionNow = time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)

func issue(t *testing.T, role string, source SessionSource, duration time.Duration) *IssuedSession {
	t.Helper()

	issued, err := CreateSession(NewSession{Role: role, SessionName: "sess", Source: source, Now: sessionNow, Duration: duration})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	return issued
}

func userSource(name string) SessionSource {
	return SessionSource{Type: SourceUser, User: name}
}

func setupRole(t *testing.T, name string) {
	t.Helper()
	setup(t)
	mustPolicy(t, "read", readAlpha)
	if _, err := CreateRole(name, 0); err != nil {
		t.Fatalf("create role: %v", err)
	}
	if _, err := AttachRolePolicy(name, "read"); err != nil {
		t.Fatalf("attach: %v", err)
	}
}

func TestSessionCredentialsShape(t *testing.T) {
	setupRole(t, "r")

	issued := issue(t, "r", userSource("alice"), time.Hour)

	if !strings.HasPrefix(issued.AccessKeyID, auth.SessionKeyPrefix) || len(issued.AccessKeyID) != 24 || !strings.HasPrefix(issued.AccessKeyID, sessionKeyIDPrefix("r")) {
		t.Errorf("access key id = %q, want %s, a 4 character role tag and 16 random characters", issued.AccessKeyID, auth.SessionKeyPrefix)
	}
	if issued.SecretKey == "" || len(issued.Token) < 40 || !issued.ExpiresAt.Equal(sessionNow.Add(time.Hour)) {
		t.Errorf("issued = %+v", issued)
	}

	other := issue(t, "r", userSource("alice"), time.Hour)
	if other.AccessKeyID == issued.AccessKeyID || other.SecretKey == issued.SecretKey || other.Token == issued.Token {
		t.Error("two sessions share a credential")
	}
}

func TestSessionTokenIsStoredHashedAndSecretWrapped(t *testing.T) {
	setupRole(t, "r")
	config.SetMasterKeyForTest(bytes.Repeat([]byte{7}, 32))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

	issued := issue(t, "r", userSource("alice"), time.Hour)

	raw, err := database.LocalStore().Get(sessionKey(issued.AccessKeyID))
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	if bytes.Contains(raw, []byte(issued.Token)) {
		t.Error("the session token is stored in clear")
	}
	if bytes.Contains(raw, []byte(issued.SecretKey)) {
		t.Error("the session secret is stored in clear although a master key is configured")
	}

	session, err := LookupSession(issued.AccessKeyID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if session.Secret() != issued.SecretKey {
		t.Error("the secret does not survive the round trip")
	}
}

func TestSessionCheckToken(t *testing.T) {
	setupRole(t, "r")
	issued := issue(t, "r", userSource("alice"), time.Hour)

	session, err := LookupSession(issued.AccessKeyID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}

	if !session.CheckToken(issued.Token) {
		t.Error("the issued token must match")
	}
	for _, wrong := range []string{"", "x", issued.Token + "x", issued.Token[:len(issued.Token)-1], strings.ToUpper(issued.Token), session.TokenHash} {
		if session.CheckToken(wrong) {
			t.Errorf("token %q must not match", wrong)
		}
	}
}

func TestSessionExpiry(t *testing.T) {
	setupRole(t, "r")
	issued := issue(t, "r", userSource("alice"), 15*time.Minute)

	session, err := LookupSession(issued.AccessKeyID)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}

	if session.Expired(sessionNow.Add(15*time.Minute - time.Second)) {
		t.Error("a session is valid until its expiry")
	}
	if !session.Expired(sessionNow.Add(15 * time.Minute)) {
		t.Error("a session is expired at its expiry")
	}
}

func TestResolveSessionFailsClosed(t *testing.T) {
	setupRole(t, "r")
	mustUser(t, "alice")

	issued := issue(t, "r", userSource("alice"), time.Hour)

	identity, err := ResolveSession(issued.AccessKeyID)
	if err != nil || identity.Role != "r" || identity.Session != "sess" {
		t.Fatalf("resolve = %+v, %v", identity, err)
	}

	if _, err := SetUserDisabled("alice", true); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, err := ResolveSession(issued.AccessKeyID); !errors.Is(err, ErrSessionInvalid) {
		t.Errorf("session of a disabled user: %v, want ErrSessionInvalid", err)
	}

	if _, err := SetUserDisabled("alice", false); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if _, err := ResolveSession(issued.AccessKeyID); err != nil {
		t.Errorf("session of a re-enabled user: %v", err)
	}

	if err := DeleteUser("alice"); err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if _, err := ResolveSession(issued.AccessKeyID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("session of a deleted user: %v, want ErrSessionNotFound", err)
	}
}

func TestOIDCSessionDoesNotDependOnAUser(t *testing.T) {
	setupRole(t, "r")

	issued := issue(t, "r", SessionSource{Type: SourceOIDC, Provider: "kc", Subject: "u1"}, time.Hour)
	if _, err := ResolveSession(issued.AccessKeyID); err != nil {
		t.Errorf("resolve: %v", err)
	}
}

func TestDeleteRoleDeletesItsSessions(t *testing.T) {
	setupRole(t, "r")
	if _, err := CreateRole("keep", 0); err != nil {
		t.Fatalf("create role: %v", err)
	}

	doomed := issue(t, "r", userSource("alice"), time.Hour)
	kept := issue(t, "keep", userSource("alice"), time.Hour)

	if err := DeleteRole("r"); err != nil {
		t.Fatalf("delete role: %v", err)
	}

	if _, err := LookupSession(doomed.AccessKeyID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("session of the deleted role: %v, want ErrSessionNotFound", err)
	}
	if _, err := LookupSession(kept.AccessKeyID); err != nil {
		t.Errorf("session of another role: %v", err)
	}
}

func TestDeleteUserDeletesTheSessionsItObtained(t *testing.T) {
	setupRole(t, "r")
	mustUser(t, "alice")

	byAlice := issue(t, "r", userSource("alice"), time.Hour)
	byProvider := issue(t, "r", SessionSource{Type: SourceOIDC, Provider: "alice", Subject: "alice"}, time.Hour)

	if err := DeleteUser("alice"); err != nil {
		t.Fatalf("delete user: %v", err)
	}

	if _, err := LookupSession(byAlice.AccessKeyID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("session obtained by the deleted user: %v, want ErrSessionNotFound", err)
	}
	if _, err := LookupSession(byProvider.AccessKeyID); err != nil {
		t.Errorf("session obtained through a provider of the same name: %v", err)
	}
}

func TestSessionListNeverShowsSecrets(t *testing.T) {
	setupRole(t, "r")
	issued := issue(t, "r", userSource("alice"), time.Hour)

	sessions, err := ListSessions()
	if err != nil || len(sessions) != 1 {
		t.Fatalf("list = %+v, %v", sessions, err)
	}

	got := sessions[0]
	if got.AccessKeyID != issued.AccessKeyID || got.Role != "r" || got.SessionName != "sess" || got.Source.User != "alice" {
		t.Errorf("session info = %+v", got)
	}
}

func TestRevokeSession(t *testing.T) {
	setupRole(t, "r")
	issued := issue(t, "r", userSource("alice"), time.Hour)

	if err := RevokeSession(issued.AccessKeyID); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := ResolveSession(issued.AccessKeyID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("revoked session: %v, want ErrSessionNotFound", err)
	}
	if err := RevokeSession(issued.AccessKeyID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("revoke twice: %v, want ErrSessionNotFound", err)
	}
}

func TestCreateSessionRejectsMalformedSessionPolicy(t *testing.T) {
	setupRole(t, "r")

	_, err := CreateSession(NewSession{Role: "r", SessionName: "s", Policy: []byte(`{"Version":"nope"}`), Now: sessionNow, Duration: time.Hour})
	if err == nil {
		t.Fatal("a malformed session policy was accepted")
	}
}

func TestSweepExpiredSessions(t *testing.T) {
	setupRole(t, "r")

	short := issue(t, "r", userSource("a"), 15*time.Minute)
	long := issue(t, "r", userSource("a"), 2*time.Hour)

	remaining, err := sweepExpiredSessions(database.LocalStore(), sessionNow.Add(time.Hour))
	if err != nil || remaining != 1 {
		t.Fatalf("sweep = %d, %v, want 1 remaining", remaining, err)
	}
	if _, err := LookupSession(short.AccessKeyID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("expired session survived the sweep: %v", err)
	}
	if _, err := LookupSession(long.AccessKeyID); err != nil {
		t.Errorf("live session was swept: %v", err)
	}

	remaining, err = sweepExpiredSessions(database.LocalStore(), sessionNow.Add(3*time.Hour))
	if err != nil || remaining != 0 {
		t.Fatalf("second sweep = %d, %v, want none left", remaining, err)
	}
}

func TestSweeperRemovesExpiredSessionsThenGoesIdle(t *testing.T) {
	setupRole(t, "r")

	expired, err := CreateSession(NewSession{Role: "r", SessionName: "old", Now: time.Now().Add(-time.Hour), Duration: time.Minute})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}

	s := &sessionSweeper{ticker: idleticker.New(10 * time.Millisecond)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := LookupSession(expired.AccessKeyID); errors.Is(err, ErrSessionNotFound) && !s.exist.Load() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the sweeper did not remove the expired session and go idle")
}

func TestSweeperStaysIdleWithoutSessions(t *testing.T) {
	setup(t)

	s := &sessionSweeper{ticker: idleticker.New(time.Hour)}
	s.exist.Store(anySession())

	if s.exist.Load() {
		t.Error("a server without sessions must not arm the sweeper")
	}
	if s.ticker.C(s.exist.Load()) != nil {
		t.Error("the ticker of an idle sweeper must not fire")
	}
}

func TestCreateSessionFailsClosedWhenTheSecretCannotBeSealed(t *testing.T) {
	setupRole(t, "r")
	config.SetMasterKeyForTest([]byte("too short to be a key"))
	t.Cleanup(func() { config.SetMasterKeyForTest(nil) })

	if _, err := CreateSession(NewSession{Role: "r", SessionName: "sess", Source: userSource("alice"), Now: sessionNow, Duration: time.Hour}); err == nil {
		t.Fatal("a session was issued although its secret could not be sealed")
	}

	sessions, err := ListSessions()
	if err != nil || len(sessions) != 0 {
		t.Errorf("sessions after the refusal = %+v, %v, want none", sessions, err)
	}
}

func TestCreateSessionRefusesAMissingRole(t *testing.T) {
	setupRole(t, "r")

	_, err := CreateSession(NewSession{Role: "ghost", SessionName: "sess", Source: userSource("alice"), Now: sessionNow, Duration: time.Hour})
	if !errors.Is(err, ErrRoleNotFound) {
		t.Fatalf("CreateSession for a deleted role = %v, want ErrRoleNotFound", err)
	}
}

func TestCreateSessionCapsTheLiveSessionsOfARole(t *testing.T) {
	setupRole(t, "r")
	if _, err := CreateRole("other", 0); err != nil {
		t.Fatalf("create role: %v", err)
	}

	db := database.LocalStore()
	var ops []database.BatchOp
	for range MaxSessionsPerRole - 1 {
		_, session, err := newSession(NewSession{Role: "r", SessionName: "sess", Source: userSource("alice"), Now: sessionNow, Duration: time.Hour})
		if err != nil {
			t.Fatalf("new session: %v", err)
		}
		op, err := putOp(sessionKey(session.AccessKeyID), session)
		if err != nil {
			t.Fatalf("put op: %v", err)
		}
		ops = append(ops, op)
	}
	if err := db.ApplyBatch(ops); err != nil {
		t.Fatalf("seed sessions: %v", err)
	}

	issue(t, "r", userSource("alice"), time.Hour)

	_, err := CreateSession(NewSession{Role: "r", SessionName: "sess", Source: userSource("alice"), Now: sessionNow, Duration: time.Hour})
	if !errors.Is(err, ErrSessionLimit) {
		t.Fatalf("session beyond the cap = %v, want ErrSessionLimit", err)
	}

	issue(t, "other", userSource("alice"), time.Hour)

	later := sessionNow.Add(2 * time.Hour)
	if _, err := CreateSession(NewSession{Role: "r", SessionName: "sess", Source: userSource("alice"), Now: later, Duration: time.Hour}); err != nil {
		t.Errorf("expired sessions must not count against the cap: %v", err)
	}
}

func TestCreateSessionOnlyReadsTheSessionsOfItsOwnRole(t *testing.T) {
	setupRole(t, "r")

	foreign := []byte(sessionPrefix + auth.SessionKeyPrefix + "!!!!" + "unrelated-record")
	if err := database.LocalStore().Put(foreign, []byte("not json")); err != nil {
		t.Fatalf("seed a record of another role: %v", err)
	}

	if _, err := CreateSession(NewSession{Role: "r", SessionName: "sess", Source: userSource("alice"), Now: sessionNow, Duration: time.Hour}); err != nil {
		t.Fatalf("creating a session decoded the sessions of other roles: %v", err)
	}
}
