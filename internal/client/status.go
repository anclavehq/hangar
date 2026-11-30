package client

import (
	"encoding/json"
	"fmt"
	"net/http"
)

// GetStatus returns server health and status information via API. A degraded server answers
// 503 with the same body, which is returned as is.
func (c *Client) GetStatus() (map[string]any, error) {
	resp, err := c.doRequest("GET", "/status", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusServiceUnavailable {
		if err := c.handleErrorResponse(resp); err != nil {
			return nil, err
		}
	}

	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return out, nil
}
