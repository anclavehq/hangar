package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Admin struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

type S3Key struct {
	AccessKeyID string   `json:"access_key_id"`
	SecretKey   string   `json:"secret_key,omitempty"`
	Permissions []string `json:"permissions"`
	Buckets     []string `json:"buckets"`
}

func NewAdmin(baseURL, token string) *Admin {
	return &Admin{BaseURL: baseURL, Token: token, HTTP: &http.Client{Timeout: 60 * time.Second}}
}

func (a *Admin) Do(method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode %s %s body: %w", method, path, err)
		}
		reader = bytes.NewReader(payload)
	}

	req, err := http.NewRequest(method, a.BaseURL+path, reader)
	if err != nil {
		return fmt.Errorf("build %s %s: %w", method, path, err)
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := a.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read %s %s response: %w", method, path, err)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s %s response %q: %w", method, path, raw, err)
	}
	return nil
}

func (a *Admin) CreateBucket(name string) error {
	return a.Do(http.MethodPut, "/admin/buckets/"+name, nil, nil)
}

func (a *Admin) CreateToken(bucket string, permissions []string) (string, error) {
	var out struct {
		Token string `json:"token"`
	}
	if err := a.Do(http.MethodPost, "/admin/buckets/"+bucket+"/tokens", map[string]any{"permissions": permissions}, &out); err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", fmt.Errorf("create token on %s returned an empty token", bucket)
	}
	return out.Token, nil
}

func (a *Admin) CreateS3Key(permissions, buckets []string) (S3Key, error) {
	var key S3Key
	if err := a.Do(http.MethodPost, "/admin/s3keys", map[string]any{"permissions": permissions, "buckets": buckets}, &key); err != nil {
		return S3Key{}, err
	}
	if key.AccessKeyID == "" || key.SecretKey == "" {
		return S3Key{}, fmt.Errorf("create s3 key returned an incomplete key %+v", key)
	}
	return key, nil
}
