package healthcheck

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/anclavehq/hangar/cmd/cmdutil"
	"github.com/anclavehq/hangar/internal/config"
)

const probeTimeout = 2 * time.Second

// Command returns `hangar healthcheck`, the probe the Docker image runs.
func Command(rt *cmdutil.Runtime) *cobra.Command {
	var configPath string

	cmd := &cobra.Command{
		Use:   "healthcheck",
		Short: "Probe GET /healthz on the local API listener; exit non-zero when unhealthy",
		Args:  cmdutil.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runHealthcheck(cmd.Context(), configPath)
		},
	}
	cmdutil.ConfigFlag(cmd, &configPath)
	return cmd
}

func runHealthcheck(ctx context.Context, configPath string) error {
	listener, err := config.ReadAPIListener(configPath)
	if err != nil {
		return err
	}

	url, err := healthURL(listener)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	return probe(ctx, probeClient(), url)
}

func healthURL(listener config.APIListener) (string, error) {
	host, port, err := net.SplitHostPort(listener.BindAddr)
	if err != nil {
		return "", fmt.Errorf("api.bind_addr %q: %w", listener.BindAddr, err)
	}

	host = loopbackFor(host)

	scheme := "http"
	if listener.TLSEnabled {
		scheme = "https"
	}

	return scheme + "://" + net.JoinHostPort(host, port) + "/healthz", nil
}

func loopbackFor(host string) string {
	switch host {
	case "", "0.0.0.0":
		return "127.0.0.1"
	case "::":
		return "::1"
	default:
		return host
	}
}

func probeClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // probes the local /healthz without credentials; the certificate names the public host, not the loopback address
		},
	}
}

func probe(ctx context.Context, client *http.Client, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("build health request %s: %w", url, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("probe %s: %w", url, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("probe %s: unexpected status %d", url, resp.StatusCode)
	}

	return nil
}
