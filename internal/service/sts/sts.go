// Package sts issues temporary credentials: AssumeRole for IAM users and
// AssumeRoleWithWebIdentity for the users of a configured OpenID Connect provider.
package sts

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/service/oidc"
	"github.com/anclavehq/hangar/internal/service/policy"
)

const (
	MaxSessionPolicyBytes = 2048
	defaultDuration       = 3600

	arnParts = 6
)

var (
	ErrAccessDenied         = errors.New("access denied")
	ErrInvalidParameter     = errors.New("invalid parameter value")
	ErrValidation           = errors.New("validation error")
	ErrMalformedPolicy      = errors.New("malformed session policy")
	ErrExpiredToken         = errors.New("identity token is expired")
	ErrInvalidIdentityToken = errors.New("invalid identity token")
	ErrIDPCommunication     = errors.New("identity provider could not be reached")
	ErrLimitExceeded        = errors.New("limit exceeded")
)

var sessionNamePattern = regexp.MustCompile(`^[\w+=,.@-]{2,64}$`)

// ValidSessionName reports whether a RoleSessionName is acceptable.
func ValidSessionName(name string) bool {
	return sessionNamePattern.MatchString(name)
}

// Request is what both actions share. Policy is an optional inline session policy.
type Request struct {
	RoleARN         string
	SessionName     string
	DurationSeconds int
	Policy          string
}

type AssumeRoleRequest struct {
	Request
	User string
}

type WebIdentityRequest struct {
	Request
	Token string
}

// Result is a new session and what the audit trail needs to know about who obtained it.
type Result struct {
	Credentials *iam.IssuedSession
	Role        string
	SessionName string
	Source      iam.SessionSource
	Audience    string
	Issuer      string
}

type Service struct {
	now    func() time.Time
	client *http.Client

	mu        sync.Mutex
	verifiers map[string]*oidc.Verifier
}

func New(now func() time.Time) *Service {
	return &Service{now: now, client: oidc.NewHTTPClient(), verifiers: map[string]*oidc.Verifier{}}
}

func (s *Service) AssumeRole(req AssumeRoleRequest) (*Result, error) {
	name, err := validateRequest(req.Request)
	if err != nil {
		return nil, err
	}
	role, err := loadRole(name)
	if err != nil {
		return nil, err
	}
	if !role.TrustsUser(req.User) {
		return nil, fmt.Errorf("%w: user %s is not trusted by role %s", ErrAccessDenied, req.User, role.Name)
	}
	if err := checkUser(req.User); err != nil {
		return nil, err
	}

	source := iam.SessionSource{Type: iam.SourceUser, User: req.User}
	return s.issue(role, req.Request, source, "", "")
}

// AssumeRoleWithWebIdentity verifies the token before it looks at the role: the token is the
// credential, so an unknown role, a role without web identity trust and a token that does not meet
// the trust all end in the same denial.
func (s *Service) AssumeRoleWithWebIdentity(ctx context.Context, req WebIdentityRequest) (*Result, error) {
	name, err := validateRequest(req.Request)
	if err != nil {
		return nil, err
	}

	provider, token, err := s.verifyToken(ctx, req.Token)
	if err != nil {
		return nil, err
	}

	role, err := loadRole(name)
	if err != nil {
		return nil, err
	}
	matched, ok := role.MatchWebIdentity(provider.Name, token.Claims)
	if !ok {
		return nil, fmt.Errorf("%w: the token does not meet the trust of role %s", ErrAccessDenied, role.Name)
	}

	source := iam.SessionSource{Type: iam.SourceOIDC, Provider: provider.Name, Subject: token.Subject, Claims: matched}
	return s.issue(role, req.Request, source, token.Audience, provider.Issuer)
}

// validateRequest checks the parameters and returns the name of the role the request names.
func validateRequest(req Request) (string, error) {
	name, err := RoleNameFromARN(req.RoleARN)
	if err != nil {
		return "", err
	}
	if !sessionNamePattern.MatchString(req.SessionName) {
		return "", fmt.Errorf("%w: RoleSessionName must be 2 to 64 characters among letters, digits and + = , . @ _ -", ErrInvalidParameter)
	}
	if err := validateSessionPolicy(req.Policy); err != nil {
		return "", err
	}
	return name, nil
}

// loadRole reads the role. An unknown role is reported as a denial so that role names cannot be probed.
func loadRole(name string) (*iam.Role, error) {
	role, err := iam.GetRole(name)
	if errors.Is(err, iam.ErrRoleNotFound) {
		return nil, fmt.Errorf("%w: role %s cannot be assumed", ErrAccessDenied, name)
	}
	if err != nil {
		return nil, err
	}
	return role, nil
}

func (s *Service) issue(role *iam.Role, req Request, source iam.SessionSource, audience, issuer string) (*Result, error) {
	seconds, err := sessionSeconds(req.DurationSeconds, role)
	if err != nil {
		return nil, err
	}

	issued, err := iam.CreateSession(iam.NewSession{
		Role:        role.Name,
		SessionName: req.SessionName,
		Policy:      []byte(req.Policy),
		Source:      source,
		Now:         s.now(),
		Duration:    time.Duration(seconds) * time.Second,
	})
	switch {
	case errors.Is(err, iam.ErrSessionLimit):
		return nil, fmt.Errorf("%w: %w", ErrLimitExceeded, err)
	case errors.Is(err, iam.ErrRoleNotFound):
		return nil, fmt.Errorf("%w: role %s cannot be assumed", ErrAccessDenied, role.Name)
	case err != nil:
		return nil, fmt.Errorf("issue session of role %s: %w", role.Name, err)
	}

	return &Result{Credentials: issued, Role: role.Name, SessionName: req.SessionName, Source: source, Audience: audience, Issuer: issuer}, nil
}

func checkUser(name string) error {
	user, err := iam.GetUser(name)
	if errors.Is(err, iam.ErrUserNotFound) {
		return fmt.Errorf("%w: user %s no longer exists", ErrAccessDenied, name)
	}
	if err != nil {
		return err
	}
	if user.Disabled {
		return fmt.Errorf("%w: user %s is disabled", ErrAccessDenied, name)
	}
	return nil
}

func sessionSeconds(requested int, role *iam.Role) (int, error) {
	if requested == 0 {
		return min(defaultDuration, role.MaxSessionSeconds), nil
	}
	if err := iam.ValidateSessionSeconds(requested); err != nil {
		return 0, fmt.Errorf("%w: %w", ErrValidation, err)
	}
	if requested > role.MaxSessionSeconds {
		return 0, fmt.Errorf("%w: DurationSeconds %d exceeds the %d seconds role %s allows", ErrValidation, requested, role.MaxSessionSeconds, role.Name)
	}
	return requested, nil
}

func validateSessionPolicy(document string) error {
	if document == "" {
		return nil
	}
	if len(document) > MaxSessionPolicyBytes {
		return fmt.Errorf("%w: the policy exceeds %d bytes", ErrMalformedPolicy, MaxSessionPolicyBytes)
	}
	if _, err := policy.ParseIdentity([]byte(document)); err != nil {
		return fmt.Errorf("%w: %w", ErrMalformedPolicy, err)
	}
	return nil
}

// RoleNameFromARN accepts arn:hangar:iam:::role/<name>, arn:aws:iam:::role/<name> and
// arn:aws:iam::<account>:role/<name>.
func RoleNameFromARN(arn string) (string, error) {
	parts := strings.SplitN(arn, ":", arnParts)
	if len(parts) != arnParts || parts[0] != "arn" || parts[2] != "iam" || parts[3] != "" {
		return "", fmt.Errorf("%w: RoleArn must look like arn:hangar:iam:::role/<name>", ErrInvalidParameter)
	}

	switch parts[1] {
	case "hangar":
		if parts[4] != "" {
			return "", fmt.Errorf("%w: RoleArn has no account", ErrInvalidParameter)
		}
	case "aws":
	default:
		return "", fmt.Errorf("%w: RoleArn partition must be hangar or aws", ErrInvalidParameter)
	}

	name, ok := strings.CutPrefix(parts[5], "role/")
	if !ok || name == "" {
		return "", fmt.Errorf("%w: RoleArn must name a role", ErrInvalidParameter)
	}
	return name, nil
}

// verifyToken tries the configured providers. Only a provider whose issuer matches the token is
// ever contacted.
func (s *Service) verifyToken(ctx context.Context, raw string) (oidc.Provider, *oidc.Token, error) {
	var failures []error

	for _, provider := range config.STSOIDCProviders() {
		verifier := s.verifierFor(provider)
		token, err := verifier.Verify(ctx, raw)
		if err == nil {
			return verifier.Provider(), token, nil
		}
		failures = append(failures, err)
	}

	if len(failures) == 0 {
		return oidc.Provider{}, nil, fmt.Errorf("%w: no identity provider is configured", ErrInvalidIdentityToken)
	}
	return oidc.Provider{}, nil, classifyTokenError(failures)
}

// classifyTokenError reports the most informative failure without echoing token content.
func classifyTokenError(failures []error) error {
	for _, target := range []struct {
		match error
		wrap  error
	}{
		{oidc.ErrProviderUnavailable, ErrIDPCommunication},
		{oidc.ErrTokenExpired, ErrExpiredToken},
	} {
		for _, failure := range failures {
			if errors.Is(failure, target.match) {
				return fmt.Errorf("%w: %w", target.wrap, failure)
			}
		}
	}
	return fmt.Errorf("%w: %w", ErrInvalidIdentityToken, failures[0])
}

func (s *Service) verifierFor(provider config.STSOIDCProvider) *oidc.Verifier {
	signature := fmt.Sprintf("%v", provider)

	s.mu.Lock()
	defer s.mu.Unlock()

	if v, ok := s.verifiers[signature]; ok {
		return v
	}
	v := oidc.NewVerifier(oidc.Provider{
		Name:       provider.Name,
		Issuer:     provider.Issuer,
		Audiences:  provider.Audiences,
		JWKSURL:    provider.JWKSURL,
		Algorithms: provider.Algorithms,
	}, s.client, s.now)
	s.verifiers[signature] = v
	return v
}
