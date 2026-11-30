package client

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/replication"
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

func replicationPath(bucketName string) string {
	return "/admin/buckets/" + url.PathEscape(bucketName) + "/replication"
}

func (c *Client) PutBucketReplication(bucketName string, cfg bucket.ReplicationConfiguration) (*bucket.ReplicationConfiguration, error) {
	return c.replicationRequest("PUT", bucketName, cfg)
}

func (c *Client) GetBucketReplication(bucketName string) (*bucket.ReplicationConfiguration, error) {
	return c.replicationRequest("GET", bucketName, nil)
}

func (c *Client) replicationRequest(method, bucketName string, body any) (*bucket.ReplicationConfiguration, error) {
	resp, err := c.doRequest(method, replicationPath(bucketName), body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out bucket.ReplicationConfiguration
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode replication configuration: %w", err)
	}
	return &out, nil
}

func (c *Client) DeleteBucketReplication(bucketName string) error {
	resp, err := c.doRequest("DELETE", replicationPath(bucketName), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return c.handleErrorResponse(resp)
}

func (c *Client) ResyncBucketReplication(bucketName, target string) error {
	resp, err := c.doRequest("POST", replicationPath(bucketName)+"/resync", map[string]string{"target": target})
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return c.handleErrorResponse(resp)
}

func (c *Client) ReplicationStatus(bucketName string) ([]replication.TargetStatus, error) {
	path := "/admin/replication/status"
	if bucketName != "" {
		path += "?bucket=" + url.QueryEscape(bucketName)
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
		Targets []replication.TargetStatus `json:"targets"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode replication status: %w", err)
	}
	return out.Targets, nil
}
