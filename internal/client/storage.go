package client

import (
	"encoding/json"
	"fmt"

	"github.com/sowahq/hangar/internal/storage"
)

func (c *Client) GetStorage() (*storage.StorageReport, error) {
	resp, err := c.doRequest("GET", "/admin/storage", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out storage.StorageReport
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode storage status: %w", err)
	}
	return &out, nil
}

func (c *Client) StartStorageHeal() (*storage.HealStatus, error) {
	return c.storageHealRequest("POST")
}

func (c *Client) GetStorageHeal() (*storage.HealStatus, error) {
	return c.storageHealRequest("GET")
}

func (c *Client) storageHealRequest(method string) (*storage.HealStatus, error) {
	resp, err := c.doRequest(method, "/admin/storage/heal", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out storage.HealStatus
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode heal status: %w", err)
	}
	return &out, nil
}
