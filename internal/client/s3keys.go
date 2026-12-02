package client

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/anclavehq/hangar/internal/api/http/response"
)

type CreateS3KeyRequest struct {
	Permissions []string `json:"permissions"`
	Buckets     []string `json:"buckets,omitempty"`
	User        string   `json:"user,omitempty"`
}

type UpdateS3KeyRequest struct {
	Permissions []string `json:"permissions"`
	Buckets     []string `json:"buckets"`
}

type S3KeyResponse struct {
	AccessKeyID    string   `json:"access_key_id"`
	SecretKey      string   `json:"secret_key,omitempty"`
	Permissions    []string `json:"permissions"`
	Buckets        []string `json:"buckets"`
	BucketsRevoked bool     `json:"buckets_revoked,omitempty"`
	CreatedAt      int64    `json:"created_at"`
	User           string   `json:"user,omitempty"`
}

type ListS3KeysResponse struct {
	Keys  []S3KeyResponse `json:"keys"`
	Count int             `json:"count"`
}

func (c *Client) CreateS3Key(req *CreateS3KeyRequest) (*S3KeyResponse, error) {
	resp, err := c.doRequest("POST", "/admin/s3keys", req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var result S3KeyResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

func (c *Client) ListS3Keys() (*ListS3KeysResponse, error) {
	resp, err := c.doRequest("GET", "/admin/s3keys", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var result ListS3KeysResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

// GetS3Key finds one access key in the listing: the admin API has no single-key read.
func (c *Client) GetS3Key(id string) (*S3KeyResponse, error) {
	list, err := c.ListS3Keys()
	if err != nil {
		return nil, err
	}
	for _, key := range list.Keys {
		if key.AccessKeyID == id {
			return &key, nil
		}
	}
	return nil, &APIError{Status: http.StatusNotFound, Code: response.CodeAccessKeyNotFound, Message: "s3 key not found: " + id}
}

func (c *Client) UpdateS3Key(id string, req *UpdateS3KeyRequest) (*S3KeyResponse, error) {
	resp, err := c.doRequest("PATCH", "/admin/s3keys/"+id, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var result S3KeyResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &result, nil
}

func (c *Client) DeleteS3Key(id string) error {
	resp, err := c.doRequest("DELETE", "/admin/s3keys/"+id, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return c.handleErrorResponse(resp)
}
