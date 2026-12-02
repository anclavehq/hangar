package auth

import (
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/pkg/crypto"
)

var (
	ErrS3KeyMasterMissing = errors.New("s3 key: master key not configured, cannot decrypt secret at rest")
	ErrS3KeyMasterInvalid = errors.New("s3 key: master key cannot derive the key that protects secrets at rest")
)

const (
	s3KeyKEKSalt = "hangar-s3key"
	s3KeyKEKInfo = "hangar-s3key-kek"
)

func s3SecretKEK() ([]byte, bool) {
	master := config.MasterKey()
	if len(master) != crypto.KeySize {
		return nil, false
	}

	kek, err := crypto.DeriveKey(master, []byte(s3KeyKEKSalt), []byte(s3KeyKEKInfo))
	if err != nil {
		return nil, false
	}

	return kek, true
}

// wrapSecret seals a secret for storage. Without a master key the secret is stored as is; a master
// key that is configured but unusable, or a failed seal, is an error and never a downgrade.
func wrapSecret(secret string) (string, bool, error) {
	if len(config.MasterKey()) == 0 {
		return secret, false, nil
	}

	kek, ok := s3SecretKEK()
	if !ok {
		return "", false, ErrS3KeyMasterInvalid
	}

	blob, err := crypto.EnvelopeSeal(kek, []byte(secret), nil)
	if err != nil {
		return "", false, fmt.Errorf("seal secret: %w", err)
	}

	return base64.StdEncoding.EncodeToString(blob), true, nil
}

func unwrapSecret(stored string) (string, error) {
	kek, ok := s3SecretKEK()
	if !ok {
		return "", ErrS3KeyMasterMissing
	}

	blob, err := base64.StdEncoding.DecodeString(stored)
	if err != nil {
		return "", err
	}

	plain, err := crypto.EnvelopeOpen(kek, blob, nil)
	if err != nil {
		return "", err
	}

	return string(plain), nil
}
