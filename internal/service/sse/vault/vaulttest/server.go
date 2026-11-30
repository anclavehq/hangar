package vaulttest

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	Mount        = "transit"
	RootToken    = "root-token"
	RoleID       = "role-id"
	SecretID     = "secret-id"
	approleLogin = "/v1/auth/approle/login"
	renewSelf    = "/v1/auth/token/renew-self"
)

type transitKey struct {
	derived  bool
	versions [][]byte
}

type Server struct {
	*httptest.Server

	Namespace    string
	LeaseSeconds int64

	Logins   atomic.Int64
	Renewals atomic.Int64
	Decrypts atomic.Int64
	Down     atomic.Bool

	mu     sync.Mutex
	tokens map[string]bool
	keys   map[string]*transitKey
	issued int
}

func NewServer(t *testing.T) *Server {
	t.Helper()

	s := newServer()
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func NewTLSServer(t *testing.T) (*Server, string) {
	t.Helper()

	s := newServer()
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)

	caFile := filepath.Join(t.TempDir(), "vault-ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatalf("write vault ca: %v", err)
	}
	return s, caFile
}

func newServer() *Server {
	return &Server{tokens: map[string]bool{RootToken: true}, keys: map[string]*transitKey{}}
}

func (s *Server) RevokeTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.tokens = map[string]bool{RootToken: true}
}

func (s *Server) AddKey(name string, derived bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.keys[name] = &transitKey{derived: derived, versions: [][]byte{randomKey()}}
}

func randomKey() []byte {
	k := make([]byte, crypto.KeySize)
	if _, err := rand.Read(k); err != nil {
		panic(err)
	}
	return k
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if s.Down.Load() {
		writeErrors(w, http.StatusServiceUnavailable, "vault is sealed")
		return
	}
	if s.Namespace != "" && r.Header.Get("X-Vault-Namespace") != s.Namespace {
		writeErrors(w, http.StatusForbidden, "permission denied")
		return
	}

	var body map[string]any
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErrors(w, http.StatusBadRequest, "invalid json")
			return
		}
	}

	if r.URL.Path == approleLogin {
		s.login(w, body)
		return
	}

	token := r.Header.Get("X-Vault-Token")
	s.mu.Lock()
	valid := s.tokens[token]
	s.mu.Unlock()
	if !valid {
		writeErrors(w, http.StatusForbidden, "permission denied")
		return
	}

	if r.URL.Path == renewSelf {
		s.Renewals.Add(1)
		writeJSON(w, map[string]any{"auth": map[string]any{"client_token": token, "lease_duration": s.LeaseSeconds, "renewable": true}})
		return
	}

	s.transit(w, r, body)
}

func (s *Server) login(w http.ResponseWriter, body map[string]any) {
	if body["role_id"] != RoleID || body["secret_id"] != SecretID {
		writeErrors(w, http.StatusBadRequest, "invalid role or secret ID")
		return
	}

	s.Logins.Add(1)
	s.mu.Lock()
	s.issued++
	token := "approle-token-" + strconv.Itoa(s.issued)
	s.tokens[token] = true
	s.mu.Unlock()

	writeJSON(w, map[string]any{"auth": map[string]any{"client_token": token, "lease_duration": s.LeaseSeconds, "renewable": true}})
}

func (s *Server) transit(w http.ResponseWriter, r *http.Request, body map[string]any) {
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/"+Mount+"/")
	if !ok {
		writeErrors(w, http.StatusNotFound, "no handler for route")
		return
	}
	parts := strings.Split(rest, "/")

	s.mu.Lock()
	defer s.mu.Unlock()

	switch {
	case len(parts) == 1 && parts[0] == "keys" && r.Method == http.MethodGet && r.URL.Query().Get("list") == "true":
		s.listKeys(w)
	case len(parts) == 2 && parts[0] == "keys" && r.Method == http.MethodGet:
		s.readKey(w, parts[1])
	case len(parts) == 2 && parts[0] == "keys" && r.Method == http.MethodPost:
		derived, _ := body["derived"].(bool)
		if _, exists := s.keys[parts[1]]; !exists {
			s.keys[parts[1]] = &transitKey{derived: derived, versions: [][]byte{randomKey()}}
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 3 && parts[0] == "keys" && parts[2] == "rotate" && r.Method == http.MethodPost:
		s.rotate(w, parts[1])
	case len(parts) == 3 && parts[0] == "datakey" && parts[1] == "plaintext":
		s.dataKey(w, parts[2], body)
	case len(parts) == 2 && parts[0] == "decrypt":
		s.decrypt(w, parts[1], body)
	case len(parts) == 2 && parts[0] == "rewrap":
		s.rewrap(w, parts[1], body)
	default:
		writeErrors(w, http.StatusNotFound, "no handler for route")
	}
}

func (s *Server) listKeys(w http.ResponseWriter) {
	if len(s.keys) == 0 {
		writeErrors(w, http.StatusNotFound)
		return
	}

	names := make([]string, 0, len(s.keys))
	for name := range s.keys {
		names = append(names, name)
	}
	writeJSON(w, map[string]any{"data": map[string]any{"keys": names}})
}

func (s *Server) readKey(w http.ResponseWriter, name string) {
	k, ok := s.keys[name]
	if !ok {
		writeErrors(w, http.StatusNotFound)
		return
	}

	versions := map[string]int64{}
	for i := range k.versions {
		versions[strconv.Itoa(i+1)] = 1700000000 + int64(i)
	}
	writeJSON(w, map[string]any{"data": map[string]any{
		"name": name, "type": "aes256-gcm96", "derived": k.derived,
		"latest_version": len(k.versions), "min_decryption_version": 1, "keys": versions,
	}})
}

func (s *Server) rotate(w http.ResponseWriter, name string) {
	k, ok := s.keys[name]
	if !ok {
		writeErrors(w, http.StatusBadRequest, "encryption key not found")
		return
	}
	k.versions = append(k.versions, randomKey())
	w.WriteHeader(http.StatusNoContent)
}

func keyContext(k *transitKey, body map[string]any) ([]byte, error) {
	raw, present := body["context"].(string)
	if !k.derived {
		return nil, nil
	}
	if !present {
		return nil, fmt.Errorf("missing 'context' for key derivation; the key was created using a derived key, which means additional, per-request information must be included in order to perform operations with the key")
	}
	return base64.StdEncoding.DecodeString(raw)
}

func (s *Server) seal(k *transitKey, plaintext, aad []byte) (string, error) {
	version := len(k.versions)
	blob, err := crypto.EnvelopeSeal(k.versions[version-1], plaintext, aad)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("vault:v%d:%s", version, base64.StdEncoding.EncodeToString(blob)), nil
}

func (s *Server) open(k *transitKey, ciphertext string, aad []byte) ([]byte, error) {
	parts := strings.SplitN(ciphertext, ":", 3)
	if len(parts) != 3 || parts[0] != "vault" {
		return nil, fmt.Errorf("invalid ciphertext: no prefix")
	}
	version, err := strconv.Atoi(strings.TrimPrefix(parts[1], "v"))
	if err != nil || version < 1 || version > len(k.versions) {
		return nil, fmt.Errorf("invalid ciphertext: unknown key version")
	}
	blob, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("invalid ciphertext: base64")
	}
	plain, err := crypto.EnvelopeOpen(k.versions[version-1], blob, aad)
	if err != nil {
		return nil, fmt.Errorf("cipher: message authentication failed")
	}
	return plain, nil
}

func (s *Server) dataKey(w http.ResponseWriter, name string, body map[string]any) {
	k, ok := s.keys[name]
	if !ok {
		writeErrors(w, http.StatusBadRequest, "encryption key not found")
		return
	}
	aad, err := keyContext(k, body)
	if err != nil {
		writeErrors(w, http.StatusBadRequest, err.Error())
		return
	}

	plaintext := randomKey()
	ciphertext, err := s.seal(k, plaintext, aad)
	if err != nil {
		writeErrors(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{"plaintext": base64.StdEncoding.EncodeToString(plaintext), "ciphertext": ciphertext}})
}

func (s *Server) decrypt(w http.ResponseWriter, name string, body map[string]any) {
	s.Decrypts.Add(1)

	k, ok := s.keys[name]
	if !ok {
		writeErrors(w, http.StatusBadRequest, "encryption key not found")
		return
	}
	aad, err := keyContext(k, body)
	if err != nil {
		writeErrors(w, http.StatusBadRequest, err.Error())
		return
	}

	ciphertext, _ := body["ciphertext"].(string)
	plain, err := s.open(k, ciphertext, aad)
	if err != nil {
		writeErrors(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{"plaintext": base64.StdEncoding.EncodeToString(plain)}})
}

func (s *Server) rewrap(w http.ResponseWriter, name string, body map[string]any) {
	k, ok := s.keys[name]
	if !ok {
		writeErrors(w, http.StatusBadRequest, "encryption key not found")
		return
	}
	aad, err := keyContext(k, body)
	if err != nil {
		writeErrors(w, http.StatusBadRequest, err.Error())
		return
	}

	ciphertext, _ := body["ciphertext"].(string)
	plain, err := s.open(k, ciphertext, aad)
	if err != nil {
		writeErrors(w, http.StatusBadRequest, err.Error())
		return
	}
	resealed, err := s.seal(k, plain, aad)
	if err != nil {
		writeErrors(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, map[string]any{"data": map[string]any{"ciphertext": resealed}})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeErrors(w http.ResponseWriter, status int, messages ...string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if messages == nil {
		messages = []string{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": messages})
}
