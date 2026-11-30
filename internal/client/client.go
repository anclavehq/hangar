package client

import (
	"bytes"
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
	"time"
)

const (
	adminTokenEnv     = "HANGAR_ADMIN_TOKEN"
	adminTokenFileEnv = "HANGAR_ADMIN_TOKEN_FILE"
	dataDirectoryEnv  = "HANGAR_DATA_DIRECTORY"

	defaultDataDirectory = "data"
)

type Client struct {
	baseURL    string
	adminToken string
	tokenErr   error
	httpClient *http.Client
}

type ErrorResponse struct {
	Error string `json:"error"`
}

func NewClient(baseURL string) *Client {
	token, err := resolveAdminToken(baseURL)
	return &Client{
		baseURL:    baseURL,
		adminToken: token,
		tokenErr:   err,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

func resolveAdminToken(baseURL string) (string, error) {
	if token := os.Getenv(adminTokenEnv); token != "" {
		return token, nil
	}

	if path := os.Getenv(adminTokenFileEnv); path != "" {
		token, err := readToken(path)
		if err != nil {
			return "", fmt.Errorf("%s: %w", adminTokenFileEnv, err)
		}
		return token, nil
	}

	if !isLoopbackURL(baseURL) {
		return "", nil
	}

	dataDir := os.Getenv(dataDirectoryEnv)
	if dataDir == "" {
		dataDir = defaultDataDirectory
	}

	token, err := readToken(filepath.Join(dataDir, "secrets", "admin-token"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return token, err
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
	return c.doRequestWith(&http.Client{}, method, path, body)
}

func (c *Client) doRequestWith(httpClient *http.Client, method, path string, body any) (*http.Response, error) {
	if c.tokenErr != nil {
		return nil, c.tokenErr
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
		return nil, fmt.Errorf("request failed: %w", err)
	}

	return resp, nil
}

func (c *Client) handleErrorResponse(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}

	var errResp ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, resp.Status)
	}

	return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errResp.Error)
}
