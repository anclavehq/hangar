package vault_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/service/sse/vault"
	"github.com/anclavehq/hangar/internal/service/sse/vault/vaulttest"
)

func newBackend(t *testing.T, srv *vaulttest.Server, auth vault.Auth) *vault.Backend {
	t.Helper()
	b, err := vault.New(vault.Config{
		Endpoint:   srv.URL,
		Mount:      vaulttest.Mount,
		Namespace:  srv.Namespace,
		DefaultKey: "hangar-default",
		Auth:       auth,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new backend: %v", err)
	}
	return b
}

func TestVaultDataKeys(t *testing.T) {
	ctx := context.Background()
	encCtx := []byte(`{"aws:s3:arn":"arn:aws:s3:::b/k"}`)

	tests := []struct {
		name    string
		derived bool
		run     func(t *testing.T, b *vault.Backend, srv *vaulttest.Server) error
		wantErr error
	}{
		{name: "derived round trip", derived: true, run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			return roundTrip(t, b, "app", encCtx, encCtx)
		}},
		{name: "plain key round trip", run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			return roundTrip(t, b, "app", encCtx, []byte("ignored by a non-derived key"))
		}},
		{name: "derived context mismatch", derived: true, wantErr: sse.ErrKMSDecryptFailed, run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			return roundTrip(t, b, "app", encCtx, []byte(`{"aws:s3:arn":"arn:aws:s3:::b/other"}`))
		}},
		{name: "unknown key", wantErr: sse.ErrKMSKeyNotFound, run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			_, err := b.GenerateDataKey(ctx, "missing", encCtx)
			return err
		}},
		{name: "default key created on first use", run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			if err := roundTrip(t, b, "hangar-default", encCtx, encCtx); err != nil {
				return err
			}
			k, err := b.KeyStatus(ctx, "hangar-default")
			if err == nil && k.LatestVersion != 1 {
				t.Fatalf("latest=%d", k.LatestVersion)
			}
			return err
		}},
		{name: "rotate and rewrap", derived: true, run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			dk, err := b.GenerateDataKey(ctx, "app", encCtx)
			if err != nil {
				return err
			}
			rotated, err := b.RotateKey(ctx, "app")
			if err != nil {
				return err
			}
			if rotated.LatestVersion != 2 {
				t.Fatalf("latest=%d want 2", rotated.LatestVersion)
			}
			rewrapped, err := b.Rewrap(ctx, "app", dk.Sealed, encCtx)
			if err != nil {
				return err
			}
			if dk.Version != 1 || rewrapped.Version != 2 {
				t.Fatalf("versions before=%d after=%d", dk.Version, rewrapped.Version)
			}
			plain, err := b.Decrypt(ctx, "app", rewrapped.Sealed, encCtx)
			if err == nil && !bytes.Equal(plain, dk.Plaintext) {
				t.Fatal("rewrap changed the data key")
			}
			return err
		}},
		{name: "list and create", run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			if _, err := b.CreateKey(ctx, "fresh", ""); err != nil {
				return err
			}
			if _, err := b.CreateKey(ctx, "fresh", ""); !errors.Is(err, sse.ErrKMSKeyExists) {
				t.Fatalf("duplicate create err=%v", err)
			}
			keys, err := b.ListKeys(ctx)
			if err == nil && len(keys) != 2 {
				t.Fatalf("keys=%+v", keys)
			}
			return err
		}},
		{name: "disable unsupported", wantErr: sse.ErrKMSOperationUnsupported, run: func(t *testing.T, b *vault.Backend, _ *vaulttest.Server) error {
			_, err := b.DisableKey(ctx, "app")
			return err
		}},
		{name: "vault down", wantErr: sse.ErrKMSUnavailable, run: func(t *testing.T, b *vault.Backend, srv *vaulttest.Server) error {
			srv.Down.Store(true)
			_, err := b.GenerateDataKey(ctx, "app", encCtx)
			return err
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := vaulttest.NewServer(t)
			srv.AddKey("app", tt.derived)
			b := newBackend(t, srv, vault.StaticToken(vaulttest.RootToken))

			if err := tt.run(t, b, srv); !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v want %v", err, tt.wantErr)
			}
		})
	}
}

func roundTrip(t *testing.T, b *vault.Backend, keyID string, sealCtx, openCtx []byte) error {
	t.Helper()
	ctx := context.Background()

	dk, err := b.GenerateDataKey(ctx, keyID, sealCtx)
	if err != nil {
		return err
	}
	if len(dk.Plaintext) != 32 || dk.Version != 1 {
		t.Fatalf("data key len=%d version=%d", len(dk.Plaintext), dk.Version)
	}

	plain, err := b.Decrypt(ctx, keyID, dk.Sealed, openCtx)
	if err != nil {
		return err
	}
	if !bytes.Equal(plain, dk.Plaintext) {
		t.Fatal("decrypted data key differs")
	}
	return nil
}

func TestVaultTokenAuth(t *testing.T) {
	tests := []struct {
		name      string
		token     string
		namespace string
		sendNS    string
		wantErr   error
	}{
		{name: "valid token", token: vaulttest.RootToken},
		{name: "rejected token", token: "wrong", wantErr: sse.ErrKMSPermissionDenied},
		{name: "namespace header", token: vaulttest.RootToken, namespace: "team-a", sendNS: "team-a"},
		{name: "missing namespace", token: vaulttest.RootToken, namespace: "team-a", wantErr: sse.ErrKMSPermissionDenied},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := vaulttest.NewServer(t)
			srv.AddKey("app", true)
			srv.Namespace = tt.namespace

			b, err := vault.New(vault.Config{Endpoint: srv.URL, Mount: vaulttest.Mount, Namespace: tt.sendNS, DefaultKey: "app", Auth: vault.StaticToken(tt.token), HTTPClient: srv.Client()})
			if err != nil {
				t.Fatalf("new: %v", err)
			}

			if _, err := b.GenerateDataKey(context.Background(), "app", nil); !errors.Is(err, tt.wantErr) {
				t.Fatalf("err=%v want %v", err, tt.wantErr)
			}
		})
	}
}

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func TestVaultAppRole(t *testing.T) {
	tests := []struct {
		name         string
		advance      time.Duration
		revoke       bool
		wantLogins   int64
		wantRenewals int64
	}{
		{name: "token reused within lease", advance: 10 * time.Second, wantLogins: 1},
		{name: "renewed before ttl", advance: 50 * time.Second, wantLogins: 1, wantRenewals: 1},
		{name: "login again after expiry", advance: 2 * time.Minute, wantLogins: 2},
		{name: "login again when token revoked", revoke: true, wantLogins: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := vaulttest.NewServer(t)
			srv.AddKey("app", true)
			srv.LeaseSeconds = 60

			c := &clock{now: time.Unix(1000, 0)}
			auth := &vault.AppRole{RoleID: vaulttest.RoleID, SecretID: vaulttest.SecretID, Now: c.Now}
			b := newBackend(t, srv, auth)
			ctx := context.Background()

			if _, err := b.GenerateDataKey(ctx, "app", nil); err != nil {
				t.Fatalf("first call: %v", err)
			}

			c.now = c.now.Add(tt.advance)
			if tt.revoke {
				srv.RevokeTokens()
			}

			if _, err := b.GenerateDataKey(ctx, "app", nil); err != nil {
				t.Fatalf("second call: %v", err)
			}
			if got := srv.Logins.Load(); got != tt.wantLogins {
				t.Fatalf("logins=%d want %d", got, tt.wantLogins)
			}
			if got := srv.Renewals.Load(); got != tt.wantRenewals {
				t.Fatalf("renewals=%d want %d", got, tt.wantRenewals)
			}
		})
	}
}

func TestVaultAppRoleBadCredentials(t *testing.T) {
	srv := vaulttest.NewServer(t)
	srv.AddKey("app", true)

	b := newBackend(t, srv, &vault.AppRole{RoleID: vaulttest.RoleID, SecretID: "wrong"})
	if _, err := b.GenerateDataKey(context.Background(), "app", nil); !errors.Is(err, sse.ErrKMSUnavailable) {
		t.Fatalf("err=%v want ErrKMSUnavailable", err)
	}
}
