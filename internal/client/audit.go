package client

import (
	"encoding/json"
	"fmt"

	"github.com/anclavehq/hangar/internal/service/audit"
)

// TailAudit returns the most recent audit events via API.
func (c *Client) TailAudit(limit int) ([]audit.Event, error) {
	path := "/admin/audit"
	if limit > 0 {
		path += fmt.Sprintf("?limit=%d", limit)
	}

	resp, err := c.doRequest("GET", path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}
	var out struct {
		Events []audit.Event `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode audit events: %w", err)
	}
	return out.Events, nil
}
