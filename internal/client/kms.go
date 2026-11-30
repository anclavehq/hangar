package client

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/service/sse"
)

type CreateKMSKeyRequest struct {
	ID          string `json:"id,omitempty"`
	Description string `json:"description,omitempty"`
}

func (c *Client) CreateKMSKey(req CreateKMSKeyRequest) (*sse.KMSKey, error) {
	return c.kmsKeyRequest("POST", "/admin/kms/keys", req)
}

func (c *Client) ListKMSKeys() ([]sse.KMSKey, error) {
	resp, err := c.doRequest("GET", "/admin/kms/keys", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out struct {
		Keys []sse.KMSKey `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode kms keys: %w", err)
	}
	return out.Keys, nil
}

func (c *Client) EnableKMSKey(id string) (*sse.KMSKey, error) {
	return c.kmsKeyRequest("POST", "/admin/kms/keys/"+url.PathEscape(id)+"/enable", nil)
}

func (c *Client) DisableKMSKey(id string) (*sse.KMSKey, error) {
	return c.kmsKeyRequest("POST", "/admin/kms/keys/"+url.PathEscape(id)+"/disable", nil)
}

func (c *Client) GetKMSKey(id string) (*sse.KMSKey, error) {
	return c.kmsKeyRequest("GET", "/admin/kms/keys/"+url.PathEscape(id), nil)
}

func (c *Client) RotateKMSKey(id string) (*sse.KMSKey, error) {
	return c.kmsKeyRequest("POST", "/admin/kms/keys/"+url.PathEscape(id)+"/rotate", nil)
}

type StartKMSRewrapRequest struct {
	Bucket string `json:"bucket,omitempty"`
}

func (c *Client) StartKMSRewrap(req StartKMSRewrapRequest) (*object.RewrapStatus, error) {
	return c.rewrapRequest("POST", req)
}

func (c *Client) GetKMSRewrap() (*object.RewrapStatus, error) {
	return c.rewrapRequest("GET", nil)
}

func (c *Client) rewrapRequest(method string, body any) (*object.RewrapStatus, error) {
	resp, err := c.doRequest(method, "/admin/kms/rewrap", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out object.RewrapStatus
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode kms rewrap status: %w", err)
	}
	return &out, nil
}

func (c *Client) kmsKeyRequest(method, path string, body any) (*sse.KMSKey, error) {
	resp, err := c.doRequest(method, path, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out sse.KMSKey
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode kms key: %w", err)
	}
	return &out, nil
}
