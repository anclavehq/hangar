// Package oidc validates the JWT identity tokens issued by an OpenID Connect provider. It is
// deliberately small and strict: three algorithms, keys only from the configured provider, and
// every claim a federation decision depends on is checked.
package oidc

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	maxTokenBytes = 8 << 10
	clockLeeway   = 60 * time.Second

	maxUnixSeconds = 1 << 40
)

var (
	ErrMalformedToken      = errors.New("malformed identity token")
	ErrAlgorithmNotAllowed = errors.New("token algorithm is not allowed")
	ErrUnknownKey          = errors.New("token key id is unknown to the provider")
	ErrBadSignature        = errors.New("token signature is invalid")
	ErrWrongIssuer         = errors.New("token issuer does not match the provider")
	ErrWrongAudience       = errors.New("token audience does not match the provider")
	ErrMissingClaim        = errors.New("token lacks a required claim")
	ErrTokenExpired        = errors.New("token is expired")
	ErrTokenNotYetValid    = errors.New("token is not valid yet")
	ErrProviderUnavailable = errors.New("identity provider keys are unavailable")
)

// Token is a validated identity token.
type Token struct {
	Subject   string
	Audience  string
	ExpiresAt time.Time
	Claims    map[string]any
}

type tokenHeader struct {
	Alg  string          `json:"alg"`
	Kid  string          `json:"kid"`
	Crit json.RawMessage `json:"crit"`
}

type parsedToken struct {
	header       tokenHeader
	claims       map[string]any
	signingInput []byte
	signature    []byte
}

func parseToken(raw string) (*parsedToken, error) {
	if len(raw) > maxTokenBytes {
		return nil, fmt.Errorf("%w: larger than %d bytes", ErrMalformedToken, maxTokenBytes)
	}

	segments := strings.Split(raw, ".")
	if len(segments) != 3 {
		return nil, fmt.Errorf("%w: expected three segments", ErrMalformedToken)
	}

	var header tokenHeader
	if err := decodeSegment(segments[0], &header); err != nil {
		return nil, fmt.Errorf("%w: header: %w", ErrMalformedToken, err)
	}
	if header.Crit != nil {
		return nil, fmt.Errorf("%w: critical header parameters are not supported", ErrMalformedToken)
	}

	var claims map[string]any
	if err := decodeSegment(segments[1], &claims); err != nil {
		return nil, fmt.Errorf("%w: claims: %w", ErrMalformedToken, err)
	}

	signature, err := base64.RawURLEncoding.DecodeString(segments[2])
	if err != nil || len(signature) == 0 {
		return nil, fmt.Errorf("%w: signature", ErrMalformedToken)
	}

	return &parsedToken{
		header:       header,
		claims:       claims,
		signingInput: []byte(segments[0] + "." + segments[1]),
		signature:    signature,
	}, nil
}

func decodeSegment(segment string, into any) error {
	data, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		return err
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(into)
}

// checkClaims validates the claims once the signature is known good.
func checkClaims(claims map[string]any, issuer string, audiences []string, now time.Time) (*Token, error) {
	if iss, _ := claims["iss"].(string); iss != issuer {
		return nil, ErrWrongIssuer
	}

	subject, _ := claims["sub"].(string)
	if subject == "" {
		return nil, fmt.Errorf("%w: sub", ErrMissingClaim)
	}

	expiresAt, ok := timeClaim(claims, "exp")
	if !ok {
		return nil, fmt.Errorf("%w: exp", ErrMissingClaim)
	}
	if now.After(expiresAt.Add(clockLeeway)) {
		return nil, ErrTokenExpired
	}

	for _, name := range []string{"nbf", "iat"} {
		if at, present := timeClaim(claims, name); present && at.Add(-clockLeeway).After(now) {
			return nil, fmt.Errorf("%w: %s", ErrTokenNotYetValid, name)
		}
	}

	audience, ok := matchAudience(claims["aud"], audiences)
	if !ok {
		return nil, ErrWrongAudience
	}

	return &Token{Subject: subject, Audience: audience, ExpiresAt: expiresAt, Claims: claims}, nil
}

func timeClaim(claims map[string]any, name string) (time.Time, bool) {
	number, ok := claims[name].(json.Number)
	if !ok {
		return time.Time{}, false
	}

	seconds, err := number.Float64()
	if err != nil || seconds < 0 || seconds > maxUnixSeconds {
		return time.Time{}, false
	}
	return time.Unix(int64(seconds), 0), true
}

func matchAudience(claim any, accepted []string) (string, bool) {
	switch aud := claim.(type) {
	case string:
		return aud, slices.Contains(accepted, aud)
	case []any:
		for _, item := range aud {
			if s, ok := item.(string); ok && slices.Contains(accepted, s) {
				return s, true
			}
		}
	}
	return "", false
}

// ClaimValues returns the values of a claim as strings: a scalar is one value, an array one value
// per element. Objects and nulls have none.
func ClaimValues(claims map[string]any, name string) []string {
	switch value := claims[name].(type) {
	case []any:
		values := make([]string, 0, len(value))
		for _, item := range value {
			if s, ok := scalarString(item); ok {
				values = append(values, s)
			}
		}
		return values
	default:
		if s, ok := scalarString(value); ok {
			return []string{s}
		}
	}
	return nil
}

func scalarString(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		return v, true
	case bool:
		return fmt.Sprint(v), true
	case json.Number:
		return v.String(), true
	}
	return "", false
}
