package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	resourcePrefix = "arn:aws:s3:::"
	maxPolicyBytes = 20 << 10
)

var (
	ErrMalformedPolicy = errors.New("malformed policy")
	ErrPolicyTooLarge  = errors.New("policy exceeds 20 KiB")
)

type Effect string

const (
	EffectAllow Effect = "Allow"
	EffectDeny  Effect = "Deny"
)

type Document struct {
	Statements []Statement
}

type Statement struct {
	Sid          string
	Effect       Effect
	Principals   principalSet
	NotPrincipal bool
	Actions      []string
	NotAction    bool
	Resources    []string
	NotResource  bool
	Conditions   []condition
}

type principalSet struct {
	anyone bool
	keys   map[string]struct{}
}

func (p principalSet) matches(principal string) bool {
	if p.anyone {
		return true
	}
	_, ok := p.keys[principal]
	return ok
}

type rawDocument struct {
	Version   string          `json:"Version"`
	ID        string          `json:"Id"`
	Statement json.RawMessage `json:"Statement"`
}

type rawStatement struct {
	Sid          string                                `json:"Sid"`
	Effect       string                                `json:"Effect"`
	Principal    json.RawMessage                       `json:"Principal"`
	NotPrincipal json.RawMessage                       `json:"NotPrincipal"`
	Action       stringList                            `json:"Action"`
	NotAction    stringList                            `json:"NotAction"`
	Resource     stringList                            `json:"Resource"`
	NotResource  stringList                            `json:"NotResource"`
	Condition    map[string]map[string]json.RawMessage `json:"Condition"`
}

type stringList []string

func (l *stringList) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*l = stringList{single}
		return nil
	}

	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf("expected a string or a list of strings: %w", err)
	}
	*l = many
	return nil
}

func ParseStored(raw []byte) (*Document, error) {
	return Parse(raw, "")
}

func Parse(raw []byte, bucket string) (*Document, error) {
	return parseDocument(raw, parseOptions{bucket: bucket})
}

// ParseIdentity reads an identity policy: the same language as a bucket policy, without a
// Principal element and with "*" accepted as a resource.
func ParseIdentity(raw []byte) (*Document, error) {
	return parseDocument(raw, parseOptions{identity: true})
}

type parseOptions struct {
	bucket   string
	identity bool
}

func parseDocument(raw []byte, opts parseOptions) (*Document, error) {
	if len(raw) > maxPolicyBytes {
		return nil, ErrPolicyTooLarge
	}

	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()

	var doc rawDocument
	if err := decoder.Decode(&doc); err != nil {
		return nil, malformed("invalid JSON: %v", err)
	}

	if doc.Version != "2012-10-17" && doc.Version != "2008-10-17" {
		return nil, malformed("Version must be 2012-10-17 or 2008-10-17")
	}

	statements, err := decodeStatements(doc.Statement)
	if err != nil {
		return nil, err
	}
	if len(statements) == 0 {
		return nil, malformed("Statement is required")
	}

	parsed := &Document{Statements: make([]Statement, 0, len(statements))}
	for i, rs := range statements {
		st, err := parseStatement(rs, opts)
		if err != nil {
			return nil, fmt.Errorf("statement %d: %w", i, err)
		}
		parsed.Statements = append(parsed.Statements, st)
	}

	return parsed, nil
}

func decodeStatements(raw json.RawMessage) ([]rawStatement, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	var single rawStatement
	if err := strictUnmarshal(raw, &single); err == nil {
		return []rawStatement{single}, nil
	}

	var many []rawStatement
	if err := strictUnmarshal(raw, &many); err != nil {
		return nil, malformed("Statement must be an object or a list of objects: %v", err)
	}
	return many, nil
}

func strictUnmarshal(raw []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out)
}

func parseStatement(rs rawStatement, opts parseOptions) (Statement, error) {
	st := Statement{Sid: rs.Sid, Effect: Effect(rs.Effect)}

	if st.Effect != EffectAllow && st.Effect != EffectDeny {
		return Statement{}, malformed("Effect must be Allow or Deny")
	}

	if opts.identity {
		if len(rs.Principal) > 0 || len(rs.NotPrincipal) > 0 {
			return Statement{}, malformed("an identity policy cannot have a Principal or NotPrincipal")
		}
		st.Principals = principalSet{anyone: true}
	} else {
		principals, notPrincipal, err := parsePrincipalFields(rs.Principal, rs.NotPrincipal)
		if err != nil {
			return Statement{}, err
		}
		st.Principals, st.NotPrincipal = principals, notPrincipal
	}

	actions, notAction, err := pickExclusive(rs.Action, rs.NotAction, "Action")
	if err != nil {
		return Statement{}, err
	}
	for _, a := range actions {
		if err := validateAction(a); err != nil {
			return Statement{}, err
		}
	}
	st.Actions, st.NotAction = lowerAll(actions), notAction

	resources, notResource, err := pickExclusive(rs.Resource, rs.NotResource, "Resource")
	if err != nil {
		return Statement{}, err
	}
	for _, r := range resources {
		if err := validateResource(r, opts); err != nil {
			return Statement{}, err
		}
	}
	st.Resources, st.NotResource = resources, notResource

	conditions, err := parseConditions(rs.Condition)
	if err != nil {
		return Statement{}, err
	}
	st.Conditions = conditions

	return st, nil
}

func pickExclusive(plain, negated stringList, field string) ([]string, bool, error) {
	switch {
	case len(plain) > 0 && len(negated) > 0:
		return nil, false, malformed("%s and Not%s cannot both be set", field, field)
	case len(plain) > 0:
		return plain, false, nil
	case len(negated) > 0:
		return negated, true, nil
	}
	return nil, false, malformed("%s is required", field)
}

func parsePrincipalFields(principal, notPrincipal json.RawMessage) (principalSet, bool, error) {
	switch {
	case len(principal) > 0 && len(notPrincipal) > 0:
		return principalSet{}, false, malformed("Principal and NotPrincipal cannot both be set")
	case len(principal) > 0:
		set, err := parsePrincipal(principal)
		return set, false, err
	case len(notPrincipal) > 0:
		set, err := parsePrincipal(notPrincipal)
		return set, true, err
	}
	return principalSet{}, false, malformed("Principal is required in a bucket policy")
}

func parsePrincipal(raw json.RawMessage) (principalSet, error) {
	var wildcard string
	if err := json.Unmarshal(raw, &wildcard); err == nil {
		if wildcard != "*" {
			return principalSet{}, malformed("Principal string must be \"*\"")
		}
		return principalSet{anyone: true}, nil
	}

	var byType map[string]stringList
	if err := json.Unmarshal(raw, &byType); err != nil {
		return principalSet{}, malformed("Principal must be \"*\" or an object")
	}

	set := principalSet{keys: map[string]struct{}{}}
	for kind, values := range byType {
		if kind != "AWS" {
			return principalSet{}, malformed("unsupported principal type %q", kind)
		}

		for _, v := range values {
			if v == "*" {
				set.anyone = true
				continue
			}
			set.keys[principalKeyID(v)] = struct{}{}
		}
	}

	return set, nil
}

func principalKeyID(value string) string {
	if slash := strings.LastIndexByte(value, '/'); strings.HasPrefix(value, "arn:") && slash >= 0 {
		return value[slash+1:]
	}
	return value
}

func validateAction(action string) error {
	lower := strings.ToLower(action)
	if lower == "*" || strings.HasPrefix(lower, "s3:") {
		return nil
	}
	return malformed("action %q is not an s3 action", action)
}

func validateResource(resource string, opts parseOptions) error {
	if opts.identity && resource == "*" {
		return nil
	}

	if !strings.HasPrefix(resource, resourcePrefix) {
		return malformed("resource %q must start with %s", resource, resourcePrefix)
	}

	if opts.bucket == "" {
		return nil
	}

	path := strings.TrimPrefix(resource, resourcePrefix)
	name, _, _ := strings.Cut(path, "/")
	if !wildcardMatch(name, opts.bucket) {
		return malformed("resource %q is outside bucket %s", resource, opts.bucket)
	}

	return nil
}

func lowerAll(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = strings.ToLower(v)
	}
	return out
}

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformedPolicy, fmt.Sprintf(format, args...))
}
