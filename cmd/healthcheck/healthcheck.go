package healthcheck

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/sowahq/hangar/internal/config"
	"github.com/urfave/cli/v2"
)

const probeTimeout = 2 * time.Second

func Command() *cli.Command {
	return &cli.Command{
		Name:  "healthcheck",
		Usage: "Probe GET /healthz on the local API listener and exit non-zero when unhealthy",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "config",
				Aliases: []string{"c"},
				Usage:   "Path to the configuration file",
				Value:   "config.toml",
			},
		},
		Action: runHealthcheck,
	}
}

func runHealthcheck(c *cli.Context) error {
	listener, err := config.ReadAPIListener(c.String("config"))
	if err != nil {
		return err
	}

	url, err := healthURL(listener)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(c.Context, probeTimeout)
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
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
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
