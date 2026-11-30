package clientip

import (
	"net/netip"
	"strings"
	"testing"
)

func TestResolve(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}

	tests := []struct {
		name         string
		peer         string
		forwardedFor string
		want         string
	}{
		{name: "an untrusted peer is the client whatever it forwards", peer: "198.51.100.9", forwardedFor: "203.0.113.7", want: "198.51.100.9"},
		{name: "a trusted peer without the header is the client", peer: "10.0.0.2", want: "10.0.0.2"},
		{name: "a trusted peer names the client", peer: "10.0.0.2", forwardedFor: "203.0.113.7", want: "203.0.113.7"},
		{name: "a value the client prepended is skipped", peer: "10.0.0.2", forwardedFor: "192.0.2.66, 203.0.113.7", want: "203.0.113.7"},
		{name: "a chain of trusted proxies is walked", peer: "10.0.0.2", forwardedFor: "203.0.113.7, 10.1.1.1", want: "203.0.113.7"},
		{name: "an unparsable hop stops at the last trusted proxy", peer: "10.0.0.2", forwardedFor: "203.0.113.7, garbage", want: "10.0.0.2"},
		{name: "an IPv6 proxy is trusted", peer: "fd00::1", forwardedFor: "2001:db8::5", want: "2001:db8::5"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var hops []string
			if tt.forwardedFor != "" {
				hops = strings.Split(tt.forwardedFor, ",")
			}

			got := resolve(netip.MustParseAddr(tt.peer), hops, proxies)
			if got.String() != tt.want {
				t.Fatalf("resolve=%s want=%s", got, tt.want)
			}
		})
	}
}
