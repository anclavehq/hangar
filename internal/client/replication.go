package client

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/sowahq/hangar/internal/service/replication"
)

func remoteTargetsPath(bucketName string) string {
	return "/admin/buckets/" + url.PathEscape(bucketName) + "/remote-targets"
}

func (c *Client) AddRemoteTarget(bucketName string, in replication.TargetInput) (*replication.TargetView, error) {
	resp, err := c.doRequest("POST", remoteTargetsPath(bucketName), in)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out replication.TargetView
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode remote target: %w", err)
	}
	return &out, nil
}

func (c *Client) ListRemoteTargets(bucketName string) ([]replication.TargetView, error) {
	resp, err := c.doRequest("GET", remoteTargetsPath(bucketName), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out struct {
		Targets []replication.TargetView `json:"targets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode remote targets: %w", err)
	}
	return out.Targets, nil
}

func (c *Client) RemoveRemoteTarget(bucketName, id string) error {
	resp, err := c.doRequest("DELETE", remoteTargetsPath(bucketName)+"/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return c.handleErrorResponse(resp)
}
