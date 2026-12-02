package oidc

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestClaimValues(t *testing.T) {
	var claims map[string]any
	decoder := json.NewDecoder(strings.NewReader(`{
		"string": "a",
		"number": 42,
		"flag": true,
		"list": ["x", "y", 7, null, {"k": "v"}],
		"object": {"k": "v"},
		"nothing": null
	}`))
	decoder.UseNumber()
	if err := decoder.Decode(&claims); err != nil {
		t.Fatalf("decode: %v", err)
	}

	tests := map[string][]string{
		"string":  {"a"},
		"number":  {"42"},
		"flag":    {"true"},
		"list":    {"x", "y", "7"},
		"object":  nil,
		"nothing": nil,
		"missing": nil,
	}
	for name, want := range tests {
		if got := ClaimValues(claims, name); !slices.Equal(got, want) {
			t.Errorf("ClaimValues(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestTimeClaimIsExactOnEveryArchitecture(t *testing.T) {
	tests := []struct {
		name    string
		seconds int64
	}{
		{name: "near future", seconds: 4_000_000_000},
		{name: "beyond the int64 nanosecond range", seconds: 1 << 35},
		{name: "upper bound", seconds: maxUnixSeconds},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			claims := map[string]any{"exp": json.Number(strconv.FormatInt(tc.seconds, 10))}

			got, ok := timeClaim(claims, "exp")
			if !ok || !got.Equal(time.Unix(tc.seconds, 0)) {
				t.Errorf("timeClaim = %v, %v, want %v", got, ok, time.Unix(tc.seconds, 0))
			}
		})
	}
}
