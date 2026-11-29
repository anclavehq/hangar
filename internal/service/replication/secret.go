package replication

import (
	"errors"
	"fmt"

	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/pkg/crypto"
)

var ErrMasterKeyMissing = errors.New("replication targets need a master key to protect their secret keys")

const (
	secretKEKSalt = "hangar-replication"
	secretKEKInfo = "hangar-replication-target-secret"
)

func secretKEK() ([]byte, error) {
	master := config.MasterKey()
	if len(master) != crypto.KeySize {
		return nil, ErrMasterKeyMissing
	}
	return crypto.DeriveKey(master, []byte(secretKEKSalt), []byte(secretKEKInfo))
}

func secretAAD(bucketName, targetID string) []byte {
	return []byte(bucketName + "\x00" + targetID)
}

func sealSecret(bucketName, targetID, secret string) ([]byte, error) {
	kek, err := secretKEK()
	if err != nil {
		return nil, err
	}

	sealed, err := crypto.EnvelopeSeal(kek, []byte(secret), secretAAD(bucketName, targetID))
	if err != nil {
		return nil, fmt.Errorf("seal secret of target %s: %w", targetID, err)
	}
	return sealed, nil
}

func openSecret(bucketName, targetID string, sealed []byte) (string, error) {
	kek, err := secretKEK()
	if err != nil {
		return "", err
	}

	plain, err := crypto.EnvelopeOpen(kek, sealed, secretAAD(bucketName, targetID))
	if err != nil {
		return "", fmt.Errorf("open secret of target %s: %w", targetID, err)
	}
	return string(plain), nil
}
