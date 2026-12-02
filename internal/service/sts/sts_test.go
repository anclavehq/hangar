package sts

import (
	"errors"
	"strings"
	"testing"
)

func TestRoleNameFromARN(t *testing.T) {
	valid := map[string]string{
		"arn:hangar:iam:::role/analysts":               "analysts",
		"arn:aws:iam:::role/analysts":                  "analysts",
		"arn:aws:iam::123456789012:role/analysts":      "analysts",
		"arn:aws:iam::anything-at-all:role/a.b@c_d-e":  "a.b@c_d-e",
		"arn:hangar:iam:::role/with:colon-is-kept-raw": "with:colon-is-kept-raw",
	}
	for arn, want := range valid {
		got, err := RoleNameFromARN(arn)
		if err != nil || got != want {
			t.Errorf("RoleNameFromARN(%q) = %q, %v, want %q", arn, got, err, want)
		}
	}

	invalid := []string{
		"",
		"analysts",
		"arn:hangar:iam:::user/alice",
		"arn:hangar:iam:::role/",
		"arn:hangar:iam::123456789012:role/analysts",
		"arn:other:iam:::role/analysts",
		"arn:aws:s3:::role/analysts",
		"arn:aws:iam:eu-west-1:123:role/analysts",
		"arn:aws:iam::123",
		strings.Repeat("a:", 20),
	}
	for _, arn := range invalid {
		if _, err := RoleNameFromARN(arn); !errors.Is(err, ErrInvalidParameter) {
			t.Errorf("RoleNameFromARN(%q) = %v, want ErrInvalidParameter", arn, err)
		}
	}
}

func TestSessionNamePattern(t *testing.T) {
	for _, name := range []string{"ab", "alice@example.com", "a+b=c,d.e-f_g", strings.Repeat("x", 64)} {
		if !sessionNamePattern.MatchString(name) {
			t.Errorf("%q must be a valid session name", name)
		}
	}
	for _, name := range []string{"", "a", strings.Repeat("x", 65), "a b", "a/b", "a\nb", "é1"} {
		if sessionNamePattern.MatchString(name) {
			t.Errorf("%q must be refused as a session name", name)
		}
	}
}

func TestValidateSessionPolicy(t *testing.T) {
	if err := validateSessionPolicy(""); err != nil {
		t.Errorf("no policy: %v", err)
	}

	valid := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}]}`
	if err := validateSessionPolicy(valid); err != nil {
		t.Errorf("valid policy: %v", err)
	}

	if err := validateSessionPolicy(`{"Version":"nope"}`); !errors.Is(err, ErrMalformedPolicy) {
		t.Errorf("malformed policy: %v, want ErrMalformedPolicy", err)
	}
	if err := validateSessionPolicy(`{"Version":"2012-10-17","Statement":[],"x":"` + strings.Repeat("a", MaxSessionPolicyBytes) + `"}`); !errors.Is(err, ErrMalformedPolicy) {
		t.Errorf("oversized policy: %v, want ErrMalformedPolicy", err)
	}
	principal := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:GetObject","Resource":"*"}]}`
	if err := validateSessionPolicy(principal); !errors.Is(err, ErrMalformedPolicy) {
		t.Errorf("policy with a Principal: %v, want ErrMalformedPolicy", err)
	}
}
