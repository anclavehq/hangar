package client

import (
	"encoding/json"
	"fmt"
)

// ListSSEKeys returns the KMS default key and the legacy SSE-S3 keyring.
func (c *Client) ListSSEKeys() (map[string]any, error) {
	resp, err := c.doRequest("GET", "/admin/sse/keys", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}

// RotateSSEKey adds a version to the KMS default key used by SSE-S3.
func (c *Client) RotateSSEKey() (map[string]any, error) {
	resp, err := c.doRequest("POST", "/admin/sse/keys/rotate", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}
