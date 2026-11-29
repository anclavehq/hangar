package policy

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

type setQualifier int

const (
	singleValued setQualifier = iota
	forAnyValue
	forAllValues
)

type condition struct {
	operator  string
	ifExists  bool
	qualifier setQualifier
	key       string
	values    []string
}

func parseConditions(raw map[string]map[string]json.RawMessage) ([]condition, error) {
	var out []condition

	for operator, keys := range raw {
		base, qualifier, ifExists := splitOperator(operator)
		if !knownOperator(base) {
			return nil, malformed("unsupported condition operator %q", operator)
		}

		for key, rawValues := range keys {
			values, err := conditionValues(rawValues)
			if err != nil {
				return nil, malformed("condition %s %s: %v", operator, key, err)
			}

			c := condition{operator: base, ifExists: ifExists, qualifier: qualifier, key: strings.ToLower(key), values: values}
			if err := c.validate(); err != nil {
				return nil, err
			}
			out = append(out, c)
		}
	}

	return out, nil
}

func splitOperator(operator string) (string, setQualifier, bool) {
	qualifier := singleValued
	switch {
	case strings.HasPrefix(operator, "ForAnyValue:"):
		qualifier, operator = forAnyValue, strings.TrimPrefix(operator, "ForAnyValue:")
	case strings.HasPrefix(operator, "ForAllValues:"):
		qualifier, operator = forAllValues, strings.TrimPrefix(operator, "ForAllValues:")
	}

	ifExists := strings.HasSuffix(operator, "IfExists")
	return strings.TrimSuffix(operator, "IfExists"), qualifier, ifExists
}

func conditionValues(raw json.RawMessage) ([]string, error) {
	var scalar any
	if err := json.Unmarshal(raw, &scalar); err != nil {
		return nil, err
	}

	items, isList := scalar.([]any)
	if !isList {
		items = []any{scalar}
	}

	values := make([]string, 0, len(items))
	for _, item := range items {
		switch v := item.(type) {
		case string:
			values = append(values, v)
		case bool:
			values = append(values, strconv.FormatBool(v))
		case float64:
			values = append(values, strconv.FormatFloat(v, 'f', -1, 64))
		default:
			return nil, fmt.Errorf("unsupported value %v", item)
		}
	}
	return values, nil
}

func (c condition) validate() error {
	positive, _ := positiveOperator(c.operator)
	switch positive {
	case "IpAddress":
		for _, v := range c.values {
			if _, err := parsePrefix(v); err != nil {
				return malformed("invalid IP or CIDR %q", v)
			}
		}
	case "NumericEquals", "NumericLessThan", "NumericLessThanEquals", "NumericGreaterThan", "NumericGreaterThanEquals":
		for _, v := range c.values {
			if _, err := strconv.ParseFloat(v, 64); err != nil {
				return malformed("invalid number %q", v)
			}
		}
	case "DateEquals", "DateLessThan", "DateLessThanEquals", "DateGreaterThan", "DateGreaterThanEquals":
		for _, v := range c.values {
			if _, err := parseDate(v); err != nil {
				return malformed("invalid date %q", v)
			}
		}
	case "Bool", "Null":
		for _, v := range c.values {
			if v != "true" && v != "false" {
				return malformed("%s takes true or false, got %q", c.operator, v)
			}
		}
	}
	return nil
}

func (c condition) holds(ctx map[string][]string) bool {
	actual, present := ctx[c.key]

	if c.operator == "Null" {
		wantMissing := c.values[0] == "true"
		return wantMissing == !present
	}

	positive, negated := positiveOperator(c.operator)
	if !present || len(actual) == 0 {
		switch c.qualifier {
		case forAllValues:
			return true
		case forAnyValue:
			return false
		}
		return c.ifExists || negated
	}

	compare := comparators[positive]
	matches := func(value string) bool {
		return anyMatches(compare, value, c.values) != negated
	}

	if c.qualifier == forAllValues {
		for _, value := range actual {
			if !matches(value) {
				return false
			}
		}
		return true
	}

	for _, value := range actual {
		if matches(value) {
			return true
		}
	}
	return false
}

func anyMatches(compare func(actual, expected string) bool, actual string, expected []string) bool {
	for _, e := range expected {
		if compare(actual, e) {
			return true
		}
	}
	return false
}

var negatedOperators = map[string]string{
	"StringNotEquals":           "StringEquals",
	"StringNotEqualsIgnoreCase": "StringEqualsIgnoreCase",
	"StringNotLike":             "StringLike",
	"ArnNotEquals":              "ArnEquals",
	"ArnNotLike":                "ArnLike",
	"NotIpAddress":              "IpAddress",
	"NumericNotEquals":          "NumericEquals",
	"DateNotEquals":             "DateEquals",
}

func positiveOperator(operator string) (string, bool) {
	if positive, ok := negatedOperators[operator]; ok {
		return positive, true
	}
	return operator, false
}

func knownOperator(operator string) bool {
	positive, _ := positiveOperator(operator)
	_, ok := comparators[positive]
	return ok || operator == "Null"
}

var comparators = map[string]func(actual, expected string) bool{
	"StringEquals":             func(a, e string) bool { return a == e },
	"StringEqualsIgnoreCase":   strings.EqualFold,
	"StringLike":               func(a, e string) bool { return wildcardMatch(e, a) },
	"ArnEquals":                func(a, e string) bool { return a == e },
	"ArnLike":                  func(a, e string) bool { return wildcardMatch(e, a) },
	"Bool":                     strings.EqualFold,
	"IpAddress":                ipInRange,
	"NumericEquals":            numeric(func(a, e float64) bool { return a == e }),
	"NumericLessThan":          numeric(func(a, e float64) bool { return a < e }),
	"NumericLessThanEquals":    numeric(func(a, e float64) bool { return a <= e }),
	"NumericGreaterThan":       numeric(func(a, e float64) bool { return a > e }),
	"NumericGreaterThanEquals": numeric(func(a, e float64) bool { return a >= e }),
	"DateEquals":               date(func(a, e time.Time) bool { return a.Equal(e) }),
	"DateLessThan":             date(func(a, e time.Time) bool { return a.Before(e) }),
	"DateLessThanEquals":       date(func(a, e time.Time) bool { return !a.After(e) }),
	"DateGreaterThan":          date(func(a, e time.Time) bool { return a.After(e) }),
	"DateGreaterThanEquals":    date(func(a, e time.Time) bool { return !a.Before(e) }),
}

func numeric(compare func(actual, expected float64) bool) func(string, string) bool {
	return func(a, e string) bool {
		av, aErr := strconv.ParseFloat(a, 64)
		ev, eErr := strconv.ParseFloat(e, 64)
		return aErr == nil && eErr == nil && compare(av, ev)
	}
}

func date(compare func(actual, expected time.Time) bool) func(string, string) bool {
	return func(a, e string) bool {
		at, aErr := parseDate(a)
		et, eErr := parseDate(e)
		return aErr == nil && eErr == nil && compare(at, et)
	}
}

func parseDate(value string) (time.Time, error) {
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Unix(seconds, 0).UTC(), nil
	}
	return time.Parse(time.RFC3339, value)
}

func ipInRange(actual, expected string) bool {
	addr, err := netip.ParseAddr(actual)
	if err != nil {
		return false
	}

	prefix, err := parsePrefix(expected)
	return err == nil && prefix.Contains(addr.Unmap())
}

func parsePrefix(value string) (netip.Prefix, error) {
	if strings.Contains(value, "/") {
		return netip.ParsePrefix(value)
	}

	addr, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	return addr.Prefix(addr.BitLen())
}
