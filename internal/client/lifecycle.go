package client

import (
	"encoding/json"
	"fmt"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/lifecycle"
)

func (c *Client) PutBucketLifecycle(name string, cfg *bucket.LifecycleConfiguration) (*bucket.LifecycleConfiguration, error) {
	resp, err := c.doRequest("PUT", fmt.Sprintf("/admin/buckets/%s/lifecycle", name), cfg)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}
	var out bucket.LifecycleConfiguration
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &out, nil
}

func (c *Client) GetBucketLifecycle(name string) (*bucket.LifecycleConfiguration, error) {
	resp, err := c.doRequest("GET", fmt.Sprintf("/admin/buckets/%s/lifecycle", name), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}
	var out bucket.LifecycleConfiguration
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	return &out, nil
}

func (c *Client) DeleteBucketLifecycle(name string) error {
	resp, err := c.doRequest("DELETE", fmt.Sprintf("/admin/buckets/%s/lifecycle", name), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return c.handleErrorResponse(resp)
}

func (c *Client) StartLifecycleRun() (*lifecycle.RunStatus, error) {
	return c.lifecycleRunRequest("POST")
}

func (c *Client) GetLifecycleRun() (*lifecycle.RunStatus, error) {
	return c.lifecycleRunRequest("GET")
}

func (c *Client) lifecycleRunRequest(method string) (*lifecycle.RunStatus, error) {
	resp, err := c.doRequest(method, "/admin/lifecycle/run", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out lifecycle.RunStatus
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode lifecycle run status: %w", err)
	}
	return &out, nil
}
