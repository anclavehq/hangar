package kes

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	BackendName = "kes"

	maxErrorBodyBytes   = 4096
	maxResponseBodySize = 1 << 20
	ndjsonContentType   = "application/x-ndjson"
)

type Config struct {
	Endpoint   string
	DefaultKey string
	HTTPClient *http.Client
}

type Backend struct {
	endpoint   string
	defaultKey string
	client     *http.Client
}

func New(cfg Config) (*Backend, error) {
	endpoint, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || endpoint.Scheme != "https" || endpoint.Host == "" {
		return nil, fmt.Errorf("kes: endpoint %q must be an https URL", cfg.Endpoint)
	}
	if cfg.DefaultKey == "" {
		return nil, errors.New("kes: default key is required")
	}
	if cfg.HTTPClient == nil {
		return nil, errors.New("kes: an mTLS HTTP client is required")
	}

	return &Backend{endpoint: endpoint.String(), defaultKey: cfg.DefaultKey, client: cfg.HTTPClient}, nil
}

func (b *Backend) Name() string { return BackendName }

func (b *Backend) DefaultKeyID() string { return b.defaultKey }

type sealedKey struct {
	Ciphertext []byte `json:"ciphertext"`
	Version    string `json:"version,omitempty"`
}

func (b *Backend) GenerateDataKey(ctx context.Context, keyID string, encryptionContext []byte) (sse.DataKey, error) {
	dk, err := b.generateDataKey(ctx, keyID, encryptionContext)
	if errors.Is(err, sse.ErrKMSKeyNotFound) && keyID == b.defaultKey {
		if _, createErr := b.CreateKey(ctx, keyID, ""); createErr != nil && !errors.Is(createErr, sse.ErrKMSKeyExists) {
			return sse.DataKey{}, createErr
		}
		dk, err = b.generateDataKey(ctx, keyID, encryptionContext)
	}
	return dk, err
}

func (b *Backend) generateDataKey(ctx context.Context, keyID string, encryptionContext []byte) (sse.DataKey, error) {
	var out struct {
		Plaintext  []byte `json:"plaintext"`
		Ciphertext []byte `json:"ciphertext"`
		Version    string `json:"version"`
	}
	if err := b.call(ctx, http.MethodPost, keyPath("generate", keyID), map[string]any{"context": encryptionContext}, &out); err != nil {
		return sse.DataKey{}, fmt.Errorf("kes generate %s: %w", keyID, err)
	}
	if len(out.Plaintext) != crypto.KeySize {
		return sse.DataKey{}, fmt.Errorf("kes generate %s: %w: data key is %d bytes", keyID, sse.ErrKMSUnavailable, len(out.Plaintext))
	}

	sealed, err := json.Marshal(sealedKey{Ciphertext: out.Ciphertext, Version: out.Version})
	if err != nil {
		return sse.DataKey{}, fmt.Errorf("kes generate %s: encode sealed key: %w", keyID, err)
	}
	return sse.DataKey{Plaintext: out.Plaintext, Sealed: sealed}, nil
}

func (b *Backend) Decrypt(ctx context.Context, keyID string, sealed, encryptionContext []byte) ([]byte, error) {
	var stored sealedKey
	if err := json.Unmarshal(sealed, &stored); err != nil || len(stored.Ciphertext) == 0 {
		return nil, fmt.Errorf("kes decrypt %s: %w: malformed sealed key", keyID, sse.ErrKMSDecryptFailed)
	}

	body := map[string]any{"ciphertext": stored.Ciphertext, "context": encryptionContext}
	if stored.Version != "" {
		body["version"] = stored.Version
	}

	var out struct {
		Plaintext []byte `json:"plaintext"`
	}
	if err := b.call(ctx, http.MethodPost, keyPath("decrypt", keyID), body, &out); err != nil {
		return nil, fmt.Errorf("kes decrypt %s: %w", keyID, err)
	}
	if len(out.Plaintext) != crypto.KeySize {
		return nil, fmt.Errorf("kes decrypt %s: %w: data key is %d bytes", keyID, sse.ErrKMSDecryptFailed, len(out.Plaintext))
	}
	return out.Plaintext, nil
}

func (b *Backend) Rewrap(context.Context, string, []byte, []byte) (sse.SealedKey, error) {
	return sse.SealedKey{}, fmt.Errorf("%w: kes keys have no versions to rewrap to", sse.ErrKMSOperationUnsupported)
}

func (b *Backend) CreateKey(ctx context.Context, id, _ string) (*sse.KMSKey, error) {
	if err := sse.ValidateKMSKeyID(id); err != nil {
		return nil, err
	}
	if err := b.call(ctx, http.MethodPost, keyPath("create", id), nil, nil); err != nil {
		return nil, fmt.Errorf("kes create key %s: %w", id, err)
	}
	return b.KeyStatus(ctx, id)
}

func (b *Backend) ListKeys(ctx context.Context) ([]sse.KMSKey, error) {
	resp, err := b.do(ctx, http.MethodGet, "/v1/key/list/", nil)
	if err != nil {
		return nil, fmt.Errorf("kes list keys: %w", err)
	}
	defer resp.Body.Close()

	names, err := decodeListing(resp)
	if err != nil {
		return nil, fmt.Errorf("kes list keys: %w", err)
	}

	keys := make([]sse.KMSKey, 0, len(names))
	for _, name := range names {
		keys = append(keys, sse.KMSKey{ID: name, Enabled: true})
	}
	return keys, nil
}

func decodeListing(resp *http.Response) ([]string, error) {
	body := io.LimitReader(resp.Body, maxResponseBodySize)

	if strings.HasPrefix(resp.Header.Get("Content-Type"), ndjsonContentType) {
		var names []string
		scanner := bufio.NewScanner(body)
		for scanner.Scan() {
			line := bytes.TrimSpace(scanner.Bytes())
			if len(line) == 0 {
				continue
			}
			var entry struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal(line, &entry); err != nil {
				return nil, fmt.Errorf("%w: decode listing: %v", sse.ErrKMSUnavailable, err)
			}
			names = append(names, entry.Name)
		}
		if err := scanner.Err(); err != nil {
			return nil, fmt.Errorf("%w: read listing: %v", sse.ErrKMSUnavailable, err)
		}
		return names, nil
	}

	var out struct {
		Names []string `json:"names"`
	}
	if err := json.NewDecoder(body).Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: decode listing: %v", sse.ErrKMSUnavailable, err)
	}
	return out.Names, nil
}

func (b *Backend) KeyStatus(ctx context.Context, id string) (*sse.KMSKey, error) {
	var out struct {
		Name      string    `json:"name"`
		CreatedAt time.Time `json:"created_at"`
	}
	if err := b.call(ctx, http.MethodGet, keyPath("describe", id), nil, &out); err != nil {
		return nil, fmt.Errorf("kes describe key %s: %w", id, err)
	}

	k := &sse.KMSKey{ID: id, Enabled: true}
	if !out.CreatedAt.IsZero() {
		k.CreatedAt = out.CreatedAt.UnixMilli()
	}
	return k, nil
}

func (b *Backend) RotateKey(context.Context, string) (*sse.KMSKey, error) {
	return nil, fmt.Errorf("%w: kes has no key rotation API", sse.ErrKMSOperationUnsupported)
}

func (b *Backend) EnableKey(context.Context, string) (*sse.KMSKey, error) {
	return nil, fmt.Errorf("%w: kes keys cannot be enabled or disabled", sse.ErrKMSOperationUnsupported)
}

func (b *Backend) DisableKey(context.Context, string) (*sse.KMSKey, error) {
	return nil, fmt.Errorf("%w: kes keys cannot be enabled or disabled", sse.ErrKMSOperationUnsupported)
}

func keyPath(action, name string) string {
	return "/v1/key/" + action + "/" + url.PathEscape(name)
}

func (b *Backend) call(ctx context.Context, method, path string, body, out any) error {
	resp, err := b.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBodySize))
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBodySize)).Decode(out); err != nil {
		return fmt.Errorf("%w: decode response: %v", sse.ErrKMSUnavailable, err)
	}
	return nil
}

func (b *Backend) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode kes request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, b.endpoint+path, reader)
	if err != nil {
		return nil, fmt.Errorf("build kes request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", sse.ErrKMSUnavailable, err)
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}

	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	return nil, statusError(resp.StatusCode, raw)
}

func statusError(status int, raw []byte) error {
	var body struct {
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(raw))
	if err := json.Unmarshal(raw, &body); err == nil && body.Message != "" {
		msg = body.Message
	}
	lower := strings.ToLower(msg)

	switch {
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", sse.ErrKMSKeyNotFound, msg)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return fmt.Errorf("%w: %w: status %d: %s", sse.ErrKMSUnavailable, sse.ErrKMSPermissionDenied, status, msg)
	case strings.Contains(lower, "already exists"):
		return fmt.Errorf("%w: %s", sse.ErrKMSKeyExists, msg)
	case status == http.StatusBadRequest && (strings.Contains(lower, "not authentic") || strings.Contains(lower, "decrypt") || strings.Contains(lower, "ciphertext")):
		return fmt.Errorf("%w: %s", sse.ErrKMSDecryptFailed, msg)
	}
	return fmt.Errorf("%w: status %d: %s", sse.ErrKMSUnavailable, status, msg)
}
