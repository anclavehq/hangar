package oidc

import (
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"

	"github.com/anclavehq/hangar/internal/config"
)

const (
	minRSABits     = 2048
	maxRSAExponent = 1<<31 - 1
	p256CoordBytes = 32
	es256SigBytes  = 2 * p256CoordBytes
)

var supportedAlgorithms = map[string]bool{config.AlgRS256: true, config.AlgES256: true, config.AlgEdDSA: true}

type jwk struct {
	key crypto.PublicKey
	alg string
}

type jwkEntry struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	N   string `json:"n"`
	E   string `json:"e"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// parseJWKS keeps the usable signature keys and skips the others, as providers publish keys of
// types and uses this server does not need.
func parseJWKS(raw []byte) (map[string]jwk, error) {
	var doc struct {
		Keys []jwkEntry `json:"keys"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("decode key set: %w", err)
	}

	keys := make(map[string]jwk, len(doc.Keys))
	for _, entry := range doc.Keys {
		if entry.Kid == "" || (entry.Use != "" && entry.Use != "sig") {
			continue
		}
		if _, dup := keys[entry.Kid]; dup {
			continue
		}

		key, err := entry.publicKey()
		if err != nil {
			continue
		}
		keys[entry.Kid] = jwk{key: key, alg: entry.Alg}
	}

	if len(keys) == 0 {
		return nil, errors.New("key set holds no usable signature key")
	}
	return keys, nil
}

func (e jwkEntry) publicKey() (crypto.PublicKey, error) {
	switch e.Kty {
	case "RSA":
		return e.rsaKey()
	case "EC":
		return e.ecKey()
	case "OKP":
		return e.okpKey()
	}
	return nil, fmt.Errorf("unsupported key type %q", e.Kty)
}

func (e jwkEntry) rsaKey() (*rsa.PublicKey, error) {
	modulus, err := decodeBigInt(e.N)
	if err != nil {
		return nil, err
	}
	exponent, err := decodeBigInt(e.E)
	if err != nil {
		return nil, err
	}

	if modulus.BitLen() < minRSABits || !exponent.IsInt64() || exponent.Int64() < 3 || exponent.Int64() > maxRSAExponent {
		return nil, errors.New("weak or invalid RSA key")
	}
	return &rsa.PublicKey{N: modulus, E: int(exponent.Int64())}, nil
}

func (e jwkEntry) ecKey() (*ecdsa.PublicKey, error) {
	if e.Crv != "P-256" {
		return nil, fmt.Errorf("unsupported curve %q", e.Crv)
	}

	x, err := decodeCoordinate(e.X, p256CoordBytes)
	if err != nil {
		return nil, err
	}
	y, err := decodeCoordinate(e.Y, p256CoordBytes)
	if err != nil {
		return nil, err
	}

	uncompressed := append(append([]byte{4}, x...), y...)
	if _, err := ecdh.P256().NewPublicKey(uncompressed); err != nil {
		return nil, fmt.Errorf("point is not on the curve: %w", err)
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, nil
}

func (e jwkEntry) okpKey() (ed25519.PublicKey, error) {
	if e.Crv != "Ed25519" {
		return nil, fmt.Errorf("unsupported curve %q", e.Crv)
	}

	x, err := decodeCoordinate(e.X, ed25519.PublicKeySize)
	if err != nil {
		return nil, err
	}
	return ed25519.PublicKey(x), nil
}

func decodeBigInt(raw string) (*big.Int, error) {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(data) == 0 {
		return nil, errors.New("invalid number")
	}
	return new(big.Int).SetBytes(data), nil
}

func decodeCoordinate(raw string, size int) ([]byte, error) {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(data) != size {
		return nil, errors.New("invalid coordinate")
	}
	return data, nil
}

// verifySignature checks the signature with the one algorithm the key type allows; a key of
// another type than the algorithm needs never verifies.
func verifySignature(alg string, key crypto.PublicKey, signingInput, signature []byte) bool {
	switch alg {
	case config.AlgRS256:
		pub, ok := key.(*rsa.PublicKey)
		if !ok {
			return false
		}
		digest := sha256.Sum256(signingInput)
		return rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], signature) == nil

	case config.AlgES256:
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok || len(signature) != es256SigBytes {
			return false
		}
		digest := sha256.Sum256(signingInput)
		r := new(big.Int).SetBytes(signature[:p256CoordBytes])
		s := new(big.Int).SetBytes(signature[p256CoordBytes:])
		return ecdsa.Verify(pub, digest[:], r, s)

	case config.AlgEdDSA:
		pub, ok := key.(ed25519.PublicKey)
		return ok && ed25519.Verify(pub, signingInput, signature)
	}
	return false
}
