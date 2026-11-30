package kestest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anclavehq/hangar/pkg/crypto"
)

const ClientCommonName = "hangar"

type Server struct {
	*httptest.Server

	CAFile   string
	CertFile string
	KeyFile  string

	Down     atomic.Bool
	Decrypts atomic.Int64

	mu   sync.Mutex
	keys map[string][]byte
}

type pki struct {
	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey
	caPEM  []byte
}

func NewServer(t *testing.T) *Server {
	t.Helper()

	p := newPKI(t)
	serverCert := p.issue(t, "kes", x509.ExtKeyUsageServerAuth)
	clientCert := p.issue(t, ClientCommonName, x509.ExtKeyUsageClientAuth)

	dir := t.TempDir()
	s := &Server{
		CAFile:   writeFile(t, dir, "ca.pem", p.caPEM),
		CertFile: writeFile(t, dir, "client.pem", clientCert.certPEM),
		KeyFile:  writeFile(t, dir, "client.key", clientCert.keyPEM),
		keys:     map[string][]byte{},
	}

	pool := x509.NewCertPool()
	pool.AddCert(p.caCert)

	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.Server.TLS = &tls.Config{
		Certificates: []tls.Certificate{serverCert.pair(t)},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		MinVersion:   tls.VersionTLS12,
	}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func (s *Server) AddKey(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.keys[name] = randomKey()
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
		writeError(w, http.StatusServiceUnavailable, "kes is unavailable")
		return
	}
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || r.TLS.PeerCertificates[0].Subject.CommonName != ClientCommonName {
		writeError(w, http.StatusForbidden, "not authorized: insufficient permissions")
		return
	}

	var body struct {
		Context    []byte `json:"context"`
		Ciphertext []byte `json:"ciphertext"`
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid json")
			return
		}
	}

	if r.URL.Path == "/v1/status" && r.Method == http.MethodGet {
		writeJSON(w, map[string]any{"version": "test", "uptime": 1})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/key/list/") && r.Method == http.MethodGet {
		s.list(w)
		return
	}

	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/key/")
	action, name, found := strings.Cut(rest, "/")
	if !ok || !found || name == "" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if action == "create" && (r.Method == http.MethodPost || r.Method == http.MethodPut) {
		if _, exists := s.keys[name]; exists {
			writeError(w, http.StatusBadRequest, "key already exists")
			return
		}
		s.keys[name] = randomKey()
		w.WriteHeader(http.StatusOK)
		return
	}

	key, exists := s.keys[name]
	if !exists {
		writeError(w, http.StatusNotFound, "key does not exist")
		return
	}

	switch {
	case action == "describe" && r.Method == http.MethodGet:
		writeJSON(w, map[string]any{"name": name, "algorithm": "AES256-GCM_SHA256", "created_at": time.Unix(1700000000, 0).UTC()})
	case action == "generate" && r.Method == http.MethodPost:
		plaintext := randomKey()
		ciphertext, err := crypto.EnvelopeSeal(key, plaintext, body.Context)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, map[string]any{"plaintext": plaintext, "ciphertext": ciphertext})
	case action == "decrypt" && r.Method == http.MethodPost:
		s.Decrypts.Add(1)
		plaintext, err := crypto.EnvelopeOpen(key, body.Ciphertext, body.Context)
		if err != nil {
			writeError(w, http.StatusBadRequest, "ciphertext is not authentic")
			return
		}
		writeJSON(w, map[string]any{"plaintext": plaintext})
	default:
		writeError(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) list(w http.ResponseWriter) {
	s.mu.Lock()
	names := make([]string, 0, len(s.keys))
	for name := range s.keys {
		names = append(names, name)
	}
	s.mu.Unlock()

	writeJSON(w, map[string]any{"names": names, "continue_at": ""})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": msg})
}

func newPKI(t *testing.T) *pki {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ca key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kestest-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("ca cert: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse ca: %v", err)
	}
	return &pki{caCert: cert, caKey: key, caPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

type issued struct {
	certPEM []byte
	keyPEM  []byte
}

func (i issued) pair(t *testing.T) tls.Certificate {
	t.Helper()
	pair, err := tls.X509KeyPair(i.certPEM, i.keyPEM)
	if err != nil {
		t.Fatalf("key pair: %v", err)
	}
	return pair
}

var serial atomic.Int64

func (p *pki) issue(t *testing.T, commonName string, usage x509.ExtKeyUsage) issued {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("leaf key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial.Add(1) + 1),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.caCert, &key.PublicKey, p.caKey)
	if err != nil {
		t.Fatalf("leaf cert: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	return issued{
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	}
}

func writeFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func (s *Server) ClientTLS(t *testing.T) *tls.Config {
	t.Helper()

	pair, err := tls.LoadX509KeyPair(s.CertFile, s.KeyFile)
	if err != nil {
		t.Fatalf("load client pair: %v", err)
	}
	caPEM, err := os.ReadFile(s.CAFile)
	if err != nil {
		t.Fatalf("read ca: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	return &tls.Config{Certificates: []tls.Certificate{pair}, RootCAs: pool, MinVersion: tls.VersionTLS12}
}
