package client

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	adminTokenEnv     = "HANGAR_ADMIN_TOKEN"
	adminTokenFileEnv = "HANGAR_ADMIN_TOKEN_FILE"
	dataDirectoryEnv  = "HANGAR_DATA_DIRECTORY"

	defaultDataDirectory = "data"
	defaultTimeout       = 30 * time.Second
)

// Options configures how the client reaches the admin API.
type Options struct {
	Server string
	// Token overrides the token discovery when not empty.
	Token string
	// Timeout bounds each request; zero means 30 seconds.
	Timeout time.Duration
	// CAFile names a PEM bundle trusted in addition to the system roots.
	CAFile string
}

type Client struct {
	baseURL     string
	adminToken  string
	tokenSource string
	timeout     time.Duration
	transport   http.RoundTripper
	httpClient  *http.Client
	initErr     error
}

type ErrorResponse struct {
	Error string `json:"error"`
}

// APIError is a non-2xx answer from the admin API.
type APIError struct {
	Status     int
	Message    string
	RetryAfter string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status)
}

// ConnectionError means the request never got an HTTP answer.
type ConnectionError struct {
	Server  string
	Refused bool
	Timeout bool
	Err     error
}

func (e *ConnectionError) Error() string {
	switch {
	case e.Refused:
		return fmt.Sprintf("cannot reach %s: connection refused", e.Server)
	case e.Timeout:
		return fmt.Sprintf("cannot reach %s: request timed out", e.Server)
	default:
		return fmt.Sprintf("cannot reach %s: %v", e.Server, e.Err)
	}
}

func (e *ConnectionError) Unwrap() error {
	return e.Err
}

// New builds a client and resolves the admin token: Options.Token, then HANGAR_ADMIN_TOKEN,
// then the file in HANGAR_ADMIN_TOKEN_FILE, then the generated token of a loopback server.
func New(opts Options) (*Client, error) {
	transport, err := newTransport(opts.CAFile)
	if err != nil {
		return nil, err
	}

	token, source, err := resolveAdminToken(opts.Token, opts.Server)
	if err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	return &Client{
		baseURL:     strings.TrimRight(opts.Server, "/"),
		adminToken:  token,
		tokenSource: source,
		timeout:     timeout,
		transport:   transport,
		httpClient:  &http.Client{Transport: transport, Timeout: timeout},
	}, nil
}

// NewClient keeps the constructor of the urfave CLI working: a resolution error surfaces on the first request.
func NewClient(baseURL string) *Client {
	c, err := New(Options{Server: baseURL})
	if err != nil {
		return &Client{initErr: err}
	}
	return c
}

// TokenSource names where the admin token came from, or returns "" when none was found.
func (c *Client) TokenSource() string {
	return c.tokenSource
}

func (c *Client) Server() string {
	return c.baseURL
}

func newTransport(caFile string) (http.RoundTripper, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if caFile == "" {
		return transport, nil
	}

	pem, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read CA file %s: %w", caFile, err)
	}

	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("CA file %s holds no PEM certificate", caFile)
	}

	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return transport, nil
}

func resolveAdminToken(explicit, baseURL string) (string, string, error) {
	if explicit != "" {
		return explicit, "--token", nil
	}

	if token := os.Getenv(adminTokenEnv); token != "" {
		return token, adminTokenEnv, nil
	}

	if path := os.Getenv(adminTokenFileEnv); path != "" {
		token, err := readToken(path)
		if err != nil {
			return "", "", fmt.Errorf("%s: %w", adminTokenFileEnv, err)
		}
		return token, adminTokenFileEnv + " (" + path + ")", nil
	}

	if !isLoopbackURL(baseURL) {
		return "", "", nil
	}

	dataDir := os.Getenv(dataDirectoryEnv)
	if dataDir == "" {
		dataDir = defaultDataDirectory
	}

	path := filepath.Join(dataDir, "secrets", "admin-token")
	token, err := readToken(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return token, path, nil
}

func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}

	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func readToken(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read admin token %s: %w", path, err)
	}
	return strings.TrimSpace(string(content)), nil
}

func (c *Client) doRequest(method, path string, body any) (*http.Response, error) {
	return c.doRequestWith(c.httpClient, method, path, body)
}

func (c *Client) doUntimedRequest(method, path string, body any) (*http.Response, error) {
	return c.doRequestWith(&http.Client{Transport: c.transport}, method, path, body)
}

func (c *Client) doRequestWith(httpClient *http.Client, method, path string, body any) (*http.Response, error) {
	if c.initErr != nil {
		return nil, c.initErr
	}

	url := c.baseURL + path

	var reqBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal request body: %w", err)
		}
		reqBody = bytes.NewBuffer(data)
	}

	req, err := http.NewRequest(method, url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	if c.adminToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.adminToken)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, c.connectionError(err)
	}

	return resp, nil
}

func (c *Client) connectionError(err error) error {
	var netErr net.Error
	return &ConnectionError{
		Server:  c.baseURL,
		Refused: errors.Is(err, syscall.ECONNREFUSED),
		Timeout: errors.As(err, &netErr) && netErr.Timeout(),
		Err:     err,
	}
}

func (c *Client) handleErrorResponse(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	apiErr := &APIError{
		Status:     resp.StatusCode,
		Message:    http.StatusText(resp.StatusCode),
		RetryAfter: resp.Header.Get("Retry-After"),
	}

	var errResp ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&errResp); err == nil && errResp.Error != "" {
		apiErr.Message = errResp.Error
	}

	return apiErr
}
