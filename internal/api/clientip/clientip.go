// Package clientip resolves the address of the client behind the trusted reverse proxies.
package clientip

import (
	"net/netip"
	"strings"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/config"
)

const localsKey = "hangar_client_ip"

// Configure makes Fiber read X-Forwarded-Proto and X-Forwarded-Host only from trusted proxies.
// ProxyHeader stays unset on purpose: Fiber would return the leftmost X-Forwarded-For entry,
// which the client writes itself when the proxy appends to the header.
func Configure(cfg *fiber.Config) {
	trusted := config.TrustedProxies()

	cfg.EnableTrustedProxyCheck = true
	cfg.TrustedProxies = make([]string, 0, len(trusted))
	for _, prefix := range trusted {
		cfg.TrustedProxies = append(cfg.TrustedProxies, prefix.String())
	}
}

// Middleware stores the resolved client address for Of. It must run before any handler that
// reads the client address.
func Middleware() fiber.Handler {
	trusted := config.TrustedProxies()

	return func(c *fiber.Ctx) error {
		peer, _ := netip.AddrFromSlice(c.Context().RemoteIP())
		c.Locals(localsKey, resolve(peer.Unmap(), forwardedFor(c), trusted).String())
		return c.Next()
	}
}

// Of returns the client address resolved by Middleware, or the peer address when the request
// did not go through it.
func Of(c *fiber.Ctx) string {
	if ip, ok := c.Locals(localsKey).(string); ok {
		return ip
	}
	return c.Context().RemoteIP().String()
}

func forwardedFor(c *fiber.Ctx) []string {
	var hops []string
	for _, value := range c.Request().Header.PeekAll(fiber.HeaderXForwardedFor) {
		hops = append(hops, strings.Split(string(value), ",")...)
	}
	return hops
}

// resolve walks X-Forwarded-For from the nearest hop and returns the first address that is not a
// trusted proxy: every entry left of it may have been written by the client.
func resolve(peer netip.Addr, hops []string, trusted []netip.Prefix) netip.Addr {
	client := peer

	for i := len(hops) - 1; i >= 0; i-- {
		if !isTrusted(client, trusted) {
			return client
		}

		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return client
		}
		client = hop.Unmap()
	}

	return client
}

func isTrusted(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, prefix := range trusted {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
