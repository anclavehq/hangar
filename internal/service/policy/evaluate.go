package policy

import "strings"

type Decision int

const (
	NotApplicable Decision = iota
	Allowed
	Denied
)

type Request struct {
	Principal string
	Action    string
	Resource  string
	Context   map[string][]string
}

func BucketResource(bucket string) string {
	return resourcePrefix + bucket
}

func ObjectResource(bucket, key string) string {
	return resourcePrefix + bucket + "/" + key
}

func (d *Document) Evaluate(r Request) Decision {
	action := strings.ToLower(r.Action)
	allowed := false

	for _, st := range d.Statements {
		if !st.applies(r.Principal, action, r.Resource, r.Context) {
			continue
		}
		if st.Effect == EffectDeny {
			return Denied
		}
		allowed = true
	}

	if allowed {
		return Allowed
	}
	return NotApplicable
}

func (st Statement) applies(principal, action, resource string, ctx map[string][]string) bool {
	if st.Principals.matchesRequest(principal) == st.NotPrincipal {
		return false
	}

	if matchesAny(st.Actions, action) == st.NotAction {
		return false
	}

	if matchesAny(st.Resources, resource) == st.NotResource {
		return false
	}

	for _, c := range st.Conditions {
		if !c.holds(ctx) {
			return false
		}
	}
	return true
}

func (p principalSet) matchesRequest(principal string) bool {
	if principal == "" {
		return p.anyone
	}
	return p.matches(principal)
}

func matchesAny(patterns []string, value string) bool {
	for _, p := range patterns {
		if wildcardMatch(p, value) {
			return true
		}
	}
	return false
}

var restrictingConditionKeys = map[string]struct{}{
	"aws:sourceip":         {},
	"aws:sourcevpc":        {},
	"aws:sourcevpce":       {},
	"aws:sourcearn":        {},
	"aws:sourceaccount":    {},
	"aws:principalaccount": {},
	"aws:principalarn":     {},
	"aws:principalorgid":   {},
	"aws:userid":           {},
}

func (d *Document) IsPublic() bool {
	for _, st := range d.Statements {
		if st.Effect != EffectAllow {
			continue
		}

		grantsEveryone := st.Principals.anyone != st.NotPrincipal
		if grantsEveryone && !restrictedToKnownCallers(st.Conditions) {
			return true
		}
	}
	return false
}

const (
	minNonPublicIPv4Bits = 8
	minNonPublicIPv6Bits = 32
	ipv4MappedPrefixBits = 96
)

func restrictedToKnownCallers(conditions []condition) bool {
	for _, c := range conditions {
		if conditionRestrictsCallers(c) {
			return true
		}
	}
	return false
}

func conditionRestrictsCallers(c condition) bool {
	if _, ok := restrictingConditionKeys[c.key]; !ok {
		return false
	}

	_, negated := positiveOperator(c.operator)
	if negated || c.operator == "Null" || len(c.values) == 0 {
		return false
	}

	if c.key == "aws:sourceip" {
		return c.operator == "IpAddress" && everyBlockIsNarrow(c.values)
	}

	if c.ifExists || c.qualifier == forAllValues {
		return false
	}
	for _, v := range c.values {
		if strings.ContainsAny(v, "*?") {
			return false
		}
	}
	return true
}

func everyBlockIsNarrow(values []string) bool {
	for _, v := range values {
		prefix, err := parsePrefix(v)
		if err != nil {
			return false
		}

		bits, minBits := prefix.Bits(), minNonPublicIPv6Bits
		switch {
		case prefix.Addr().Is4():
			minBits = minNonPublicIPv4Bits
		case prefix.Addr().Is4In6():
			bits, minBits = bits-ipv4MappedPrefixBits, minNonPublicIPv4Bits
		}
		if bits < minBits {
			return false
		}
	}
	return true
}

func wildcardMatch(pattern, value string) bool {
	p, v := 0, 0
	star, mark := -1, 0

	for v < len(value) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == value[v]):
			p++
			v++
		case p < len(pattern) && pattern[p] == '*':
			star, mark = p, v
			p++
		case star >= 0:
			p = star + 1
			mark++
			v = mark
		default:
			return false
		}
	}

	for p < len(pattern) && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
