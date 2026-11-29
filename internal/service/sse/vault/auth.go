package vault

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Auth interface {
	Token(ctx context.Context, b *Backend) (string, error)
	Refresh(ctx context.Context, b *Backend) (string, error)
}

type StaticToken string

func (t StaticToken) Token(context.Context, *Backend) (string, error) {
	return string(t), nil
}

func (t StaticToken) Refresh(context.Context, *Backend) (string, error) {
	return "", errors.New("vault: the configured token was rejected")
}

type authResponse struct {
	ClientToken   string `json:"client_token"`
	LeaseDuration int64  `json:"lease_duration"`
	Renewable     bool   `json:"renewable"`
}

type AppRole struct {
	Mount    string
	RoleID   string
	SecretID string
	Now      func() time.Time

	mu        sync.Mutex
	token     string
	renewable bool
	issuedAt  time.Time
	expiresAt time.Time
}

const defaultAppRoleMount = "approle"

func (a *AppRole) now() time.Time {
	if a.Now == nil {
		return time.Now()
	}
	return a.Now()
}

func (a *AppRole) Token(ctx context.Context, b *Backend) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.now()
	switch {
	case a.token == "":
		return a.login(ctx, b)
	case a.expiresAt.IsZero():
		return a.token, nil
	case !now.Before(a.expiresAt):
		return a.login(ctx, b)
	case !now.Before(a.renewAt()):
		return a.renew(ctx, b)
	}
	return a.token, nil
}

func (a *AppRole) Refresh(ctx context.Context, b *Backend) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.login(ctx, b)
}

func (a *AppRole) renewAt() time.Time {
	lease := a.expiresAt.Sub(a.issuedAt)
	return a.issuedAt.Add(lease * 2 / 3)
}

func (a *AppRole) login(ctx context.Context, b *Backend) (string, error) {
	mount := strings.Trim(a.Mount, "/")
	if mount == "" {
		mount = defaultAppRoleMount
	}

	body := map[string]string{"role_id": a.RoleID, "secret_id": a.SecretID}
	env, err := b.roundTrip(ctx, http.MethodPost, "/v1/auth/"+url.PathEscape(mount)+"/login", "", body)
	if err != nil {
		return "", fmt.Errorf("vault approle login: %w", err)
	}
	return a.store(env.Auth)
}

func (a *AppRole) renew(ctx context.Context, b *Backend) (string, error) {
	if !a.renewable {
		return a.login(ctx, b)
	}

	env, err := b.roundTrip(ctx, http.MethodPost, "/v1/auth/token/renew-self", a.token, map[string]string{})
	if err != nil {
		return a.login(ctx, b)
	}
	return a.store(env.Auth)
}

func (a *AppRole) store(auth *authResponse) (string, error) {
	if auth == nil || auth.ClientToken == "" {
		return "", errors.New("vault approle login: response carries no client token")
	}

	a.token = auth.ClientToken
	a.renewable = auth.Renewable
	a.issuedAt = a.now()
	a.expiresAt = time.Time{}
	if auth.LeaseDuration > 0 {
		a.expiresAt = a.issuedAt.Add(time.Duration(auth.LeaseDuration) * time.Second)
	}
	return a.token, nil
}
