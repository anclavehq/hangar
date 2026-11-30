package client

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func (c *Client) PutBucketPolicy(name string, raw []byte) error {
	resp, err := c.doRequest("PUT", fmt.Sprintf("/admin/buckets/%s/policy", name), json.RawMessage(raw))
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return c.handleErrorResponse(resp)
}

func (c *Client) GetBucketPolicy(name string) ([]byte, error) {
	resp, err := c.doRequest("GET", fmt.Sprintf("/admin/buckets/%s/policy", name), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read policy: %w", err)
	}
	return raw, nil
}

func (c *Client) DeleteBucketPolicy(name string) error {
	resp, err := c.doRequest("DELETE", fmt.Sprintf("/admin/buckets/%s/policy", name), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return c.handleErrorResponse(resp)
}

func (c *Client) PutPublicAccessBlock(name string, cfg bucket.PublicAccessBlock) (*bucket.PublicAccessBlock, error) {
	resp, err := c.doRequest("PUT", fmt.Sprintf("/admin/buckets/%s/public-access-block", name), cfg)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return c.decodePublicAccessBlock(resp)
}

func (c *Client) GetPublicAccessBlock(name string) (*bucket.PublicAccessBlock, error) {
	resp, err := c.doRequest("GET", fmt.Sprintf("/admin/buckets/%s/public-access-block", name), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	return c.decodePublicAccessBlock(resp)
}

func (c *Client) DeletePublicAccessBlock(name string) error {
	resp, err := c.doRequest("DELETE", fmt.Sprintf("/admin/buckets/%s/public-access-block", name), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	return c.handleErrorResponse(resp)
}

func (c *Client) decodePublicAccessBlock(resp *http.Response) (*bucket.PublicAccessBlock, error) {
	if err := c.handleErrorResponse(resp); err != nil {
		return nil, err
	}

	var out bucket.PublicAccessBlock
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode public access block: %w", err)
	}
	return &out, nil
}
