package vault

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	BackendName = "vault"

	headerToken     = "X-Vault-Token"
	headerNamespace = "X-Vault-Namespace"

	transitKeyType      = "aes256-gcm96"
	dataKeyBits         = crypto.KeySize * 8
	ciphertextPrefix    = "vault:v"
	maxErrorBodyBytes   = 4096
	maxResponseBodySize = 1 << 20
)

type Config struct {
	Endpoint   string
	Mount      string
	Namespace  string
	DefaultKey string
	Auth       Auth
	HTTPClient *http.Client
}

type Backend struct {
	endpoint   *url.URL
	mount      string
	namespace  string
	defaultKey string
	auth       Auth
	client     *http.Client

	derivedMu sync.Mutex
	derived   map[string]bool
}

func New(cfg Config) (*Backend, error) {
	endpoint, err := url.Parse(strings.TrimRight(cfg.Endpoint, "/"))
	if err != nil || endpoint.Scheme == "" || endpoint.Host == "" {
		return nil, fmt.Errorf("vault: endpoint %q must be an absolute URL", cfg.Endpoint)
	}
	if cfg.Mount == "" {
		return nil, errors.New("vault: transit mount is required")
	}
	if cfg.DefaultKey == "" {
		return nil, errors.New("vault: default key is required")
	}
	if cfg.Auth == nil {
		return nil, errors.New("vault: an auth method is required")
	}

	client := cfg.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}

	return &Backend{
		endpoint:   endpoint,
		mount:      strings.Trim(cfg.Mount, "/"),
		namespace:  cfg.Namespace,
		defaultKey: cfg.DefaultKey,
		auth:       cfg.Auth,
		client:     client,
		derived:    map[string]bool{},
	}, nil
}

func (b *Backend) Name() string { return BackendName }

func (b *Backend) DefaultKeyID() string { return b.defaultKey }

type dataKeyResponse struct {
	Plaintext  string `json:"plaintext"`
	Ciphertext string `json:"ciphertext"`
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
	body, err := b.contextBody(ctx, keyID, encryptionContext, map[string]any{"bits": dataKeyBits})
	if err != nil {
		return sse.DataKey{}, err
	}

	var out dataKeyResponse
	if err := b.call(ctx, http.MethodPost, b.transitPath("datakey", "plaintext", keyID), body, &out); err != nil {
		return sse.DataKey{}, fmt.Errorf("vault datakey %s: %w", keyID, err)
	}

	plaintext, err := decodeDataKey(out.Plaintext)
	if err != nil {
		return sse.DataKey{}, fmt.Errorf("vault datakey %s: %w", keyID, err)
	}

	version, err := ciphertextVersion(out.Ciphertext)
	if err != nil {
		return sse.DataKey{}, fmt.Errorf("vault datakey %s: %w", keyID, err)
	}
	return sse.DataKey{Plaintext: plaintext, Sealed: []byte(out.Ciphertext), Version: version}, nil
}

func (b *Backend) Decrypt(ctx context.Context, keyID string, sealed, encryptionContext []byte) ([]byte, error) {
	body, err := b.contextBody(ctx, keyID, encryptionContext, map[string]any{"ciphertext": string(sealed)})
	if err != nil {
		return nil, err
	}

	var out struct {
		Plaintext string `json:"plaintext"`
	}
	if err := b.call(ctx, http.MethodPost, b.transitPath("decrypt", keyID), body, &out); err != nil {
		return nil, fmt.Errorf("vault decrypt %s: %w", keyID, err)
	}

	plaintext, err := decodeDataKey(out.Plaintext)
	if err != nil {
		return nil, fmt.Errorf("vault decrypt %s: %w", keyID, err)
	}
	return plaintext, nil
}

func (b *Backend) Rewrap(ctx context.Context, keyID string, sealed, encryptionContext []byte) (sse.SealedKey, error) {
	body, err := b.contextBody(ctx, keyID, encryptionContext, map[string]any{"ciphertext": string(sealed)})
	if err != nil {
		return sse.SealedKey{}, err
	}

	var out struct {
		Ciphertext string `json:"ciphertext"`
	}
	if err := b.call(ctx, http.MethodPost, b.transitPath("rewrap", keyID), body, &out); err != nil {
		return sse.SealedKey{}, fmt.Errorf("vault rewrap %s: %w", keyID, err)
	}

	version, err := ciphertextVersion(out.Ciphertext)
	if err != nil {
		return sse.SealedKey{}, fmt.Errorf("vault rewrap %s: %w", keyID, err)
	}
	return sse.SealedKey{Sealed: []byte(out.Ciphertext), Version: version}, nil
}

func (b *Backend) CreateKey(ctx context.Context, id, _ string) (*sse.KMSKey, error) {
	if err := sse.ValidateKMSKeyID(id); err != nil {
		return nil, err
	}

	if _, err := b.KeyStatus(ctx, id); err == nil {
		return nil, fmt.Errorf("%w: %s", sse.ErrKMSKeyExists, id)
	} else if !errors.Is(err, sse.ErrKMSKeyNotFound) {
		return nil, err
	}

	body := map[string]any{"type": transitKeyType, "derived": true}
	if err := b.call(ctx, http.MethodPost, b.transitPath("keys", id), body, nil); err != nil {
		return nil, fmt.Errorf("vault create key %s: %w", id, err)
	}
	return b.KeyStatus(ctx, id)
}

func (b *Backend) ListKeys(ctx context.Context) ([]sse.KMSKey, error) {
	var out struct {
		Keys []string `json:"keys"`
	}
	err := b.call(ctx, http.MethodGet, b.transitPath("keys")+"?list=true", nil, &out)
	if errors.Is(err, sse.ErrKMSKeyNotFound) {
		return []sse.KMSKey{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("vault list keys: %w", err)
	}

	keys := make([]sse.KMSKey, 0, len(out.Keys))
	for _, name := range out.Keys {
		keys = append(keys, sse.KMSKey{ID: name, Enabled: true})
	}
	return keys, nil
}

type keyResponse struct {
	Name          string                     `json:"name"`
	Derived       bool                       `json:"derived"`
	LatestVersion int64                      `json:"latest_version"`
	Keys          map[string]json.RawMessage `json:"keys"`
}

func (k *keyResponse) latestVersion() int64 {
	latest := k.LatestVersion
	for v := range k.Keys {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > latest {
			latest = n
		}
	}
	return latest
}

func (k *keyResponse) createdAtMilli() int64 {
	var seconds int64
	if err := json.Unmarshal(k.Keys["1"], &seconds); err != nil {
		return 0
	}
	return seconds * 1000
}

func (b *Backend) readKey(ctx context.Context, id string) (*keyResponse, error) {
	var out keyResponse
	if err := b.call(ctx, http.MethodGet, b.transitPath("keys", id), nil, &out); err != nil {
		return nil, fmt.Errorf("vault read key %s: %w", id, err)
	}

	b.derivedMu.Lock()
	b.derived[id] = out.Derived
	b.derivedMu.Unlock()

	return &out, nil
}

func (b *Backend) KeyStatus(ctx context.Context, id string) (*sse.KMSKey, error) {
	k, err := b.readKey(ctx, id)
	if err != nil {
		return nil, err
	}
	return &sse.KMSKey{ID: id, Enabled: true, CreatedAt: k.createdAtMilli(), LatestVersion: k.latestVersion()}, nil
}

func (b *Backend) RotateKey(ctx context.Context, id string) (*sse.KMSKey, error) {
	if err := b.call(ctx, http.MethodPost, b.transitPath("keys", id, "rotate"), map[string]any{}, nil); err != nil {
		return nil, fmt.Errorf("vault rotate key %s: %w", id, err)
	}
	return b.KeyStatus(ctx, id)
}

func (b *Backend) EnableKey(context.Context, string) (*sse.KMSKey, error) {
	return nil, fmt.Errorf("%w: vault transit keys cannot be enabled or disabled", sse.ErrKMSOperationUnsupported)
}

func (b *Backend) DisableKey(context.Context, string) (*sse.KMSKey, error) {
	return nil, fmt.Errorf("%w: vault transit keys cannot be enabled or disabled", sse.ErrKMSOperationUnsupported)
}

func (b *Backend) isDerived(ctx context.Context, keyID string) (bool, error) {
	b.derivedMu.Lock()
	derived, known := b.derived[keyID]
	b.derivedMu.Unlock()
	if known {
		return derived, nil
	}

	k, err := b.readKey(ctx, keyID)
	if err != nil {
		return false, err
	}
	return k.Derived, nil
}

func (b *Backend) contextBody(ctx context.Context, keyID string, encryptionContext []byte, body map[string]any) (map[string]any, error) {
	derived, err := b.isDerived(ctx, keyID)
	if err != nil {
		return nil, err
	}
	if derived {
		body["context"] = base64.StdEncoding.EncodeToString(encryptionContext)
	}
	return body, nil
}

func (b *Backend) transitPath(parts ...string) string {
	escaped := make([]string, 0, len(parts)+2)
	escaped = append(escaped, "v1", b.mount)
	for _, p := range parts {
		escaped = append(escaped, url.PathEscape(p))
	}
	return "/" + strings.Join(escaped, "/")
}

func (b *Backend) call(ctx context.Context, method, path string, body, out any) error {
	token, err := b.auth.Token(ctx, b)
	if err != nil {
		return err
	}

	err = b.send(ctx, method, path, token, body, out)
	if !errors.Is(err, errPermissionDenied) {
		return err
	}

	token, refreshErr := b.auth.Refresh(ctx, b)
	if refreshErr != nil {
		return errors.Join(err, refreshErr)
	}
	return b.send(ctx, method, path, token, body, out)
}

var errPermissionDenied = errors.New("vault permission denied")

type envelope struct {
	Data   json.RawMessage `json:"data"`
	Auth   *authResponse   `json:"auth"`
	Errors []string        `json:"errors"`
}

func (b *Backend) send(ctx context.Context, method, path, token string, body, out any) error {
	env, err := b.roundTrip(ctx, method, path, token, body)
	if err != nil {
		return err
	}
	if out == nil || len(env.Data) == 0 || string(env.Data) == "null" {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("%w: decode response: %v", sse.ErrKMSUnavailable, err)
	}
	return nil
}

func (b *Backend) roundTrip(ctx context.Context, method, path, token string, body any) (*envelope, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode vault request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, b.endpoint.String()+path, reader)
	if err != nil {
		return nil, fmt.Errorf("build vault request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(headerToken, token)
	}
	if b.namespace != "" {
		req.Header.Set(headerNamespace, b.namespace)
	}

	resp, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", sse.ErrKMSUnavailable, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodySize))
	if err != nil {
		return nil, fmt.Errorf("%w: read response: %v", sse.ErrKMSUnavailable, err)
	}

	var env envelope
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &env); err != nil && resp.StatusCode < 300 {
			return nil, fmt.Errorf("%w: decode response: %v", sse.ErrKMSUnavailable, err)
		}
	}

	if resp.StatusCode >= 300 {
		return nil, statusError(resp.StatusCode, env.Errors, raw)
	}
	return &env, nil
}

func statusError(status int, messages []string, raw []byte) error {
	msg := strings.Join(messages, "; ")
	if msg == "" {
		msg = string(raw[:min(len(raw), maxErrorBodyBytes)])
	}
	lower := strings.ToLower(msg)

	switch {
	case status == http.StatusNotFound:
		return fmt.Errorf("%w: %s", sse.ErrKMSKeyNotFound, msg)
	case status == http.StatusForbidden:
		return fmt.Errorf("%w: %w: %w: %s", sse.ErrKMSUnavailable, sse.ErrKMSPermissionDenied, errPermissionDenied, msg)
	case status == http.StatusBadRequest && strings.Contains(lower, "not found"):
		return fmt.Errorf("%w: %s", sse.ErrKMSKeyNotFound, msg)
	case status == http.StatusBadRequest && (strings.Contains(lower, "decrypt") || strings.Contains(lower, "authentication failed") || strings.Contains(lower, "invalid ciphertext")):
		return fmt.Errorf("%w: %s", sse.ErrKMSDecryptFailed, msg)
	}
	return fmt.Errorf("%w: status %d: %s", sse.ErrKMSUnavailable, status, msg)
}

func decodeDataKey(b64 string) ([]byte, error) {
	plaintext, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("%w: data key is not base64", sse.ErrKMSDecryptFailed)
	}
	if len(plaintext) != crypto.KeySize {
		return nil, fmt.Errorf("%w: data key is %d bytes, want %d", sse.ErrKMSDecryptFailed, len(plaintext), crypto.KeySize)
	}
	return plaintext, nil
}

func ciphertextVersion(ciphertext string) (int64, error) {
	rest, ok := strings.CutPrefix(ciphertext, ciphertextPrefix)
	if !ok {
		return 0, fmt.Errorf("%w: unexpected ciphertext format", sse.ErrKMSUnavailable)
	}

	digits, _, ok := strings.Cut(rest, ":")
	if !ok {
		return 0, fmt.Errorf("%w: unexpected ciphertext format", sse.ErrKMSUnavailable)
	}

	version, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || version < 1 {
		return 0, fmt.Errorf("%w: unexpected ciphertext version %q", sse.ErrKMSUnavailable, digits)
	}
	return version, nil
}
