package replication

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/pkg/crypto"
)

var (
	ErrMasterKeyMissing = errors.New("replication targets sealed before the KMS need the master key to be read")
	ErrSecretKMS        = errors.New("the KMS could not seal or open the target secret key")
)

const (
	secretKEKSalt = "hangar-replication"
	secretKEKInfo = "hangar-replication-target-secret"

	secretContextBucket = "hangar:bucket"
	secretContextTarget = "hangar:replication-target"
)

type sealedSecret struct {
	keyID  string
	dek    []byte
	secret []byte
}

func secretAAD(bucketName, targetID string) []byte {
	return []byte(bucketName + "\x00" + targetID)
}

func secretContext(bucketName, targetID string) ([]byte, error) {
	encCtx, err := json.Marshal(map[string]string{secretContextBucket: bucketName, secretContextTarget: targetID})
	if err != nil {
		return nil, fmt.Errorf("encode secret context of target %s: %w", targetID, err)
	}
	return encCtx, nil
}

func sealSecret(ctx context.Context, bucketName, targetID, secret string) (sealedSecret, error) {
	encCtx, err := secretContext(bucketName, targetID)
	if err != nil {
		return sealedSecret{}, err
	}

	dk, keyID, err := sse.GenerateDataKey(ctx, "", encCtx)
	if err != nil {
		return sealedSecret{}, fmt.Errorf("%w: seal secret of target %s: %w", ErrSecretKMS, targetID, err)
	}

	sealed, err := crypto.EnvelopeSeal(dk.Plaintext, []byte(secret), secretAAD(bucketName, targetID))
	if err != nil {
		return sealedSecret{}, fmt.Errorf("seal secret of target %s: %w", targetID, err)
	}
	return sealedSecret{keyID: keyID, dek: dk.Sealed, secret: sealed}, nil
}

func (s sealedSecret) applyTo(t *bucket.RemoteTarget) {
	t.SecretKeyID = s.keyID
	t.SealedSecretKey = s.dek
	t.SealedSecret = s.secret
}

func openSecret(ctx context.Context, bucketName string, target bucket.RemoteTarget) (string, error) {
	if target.SecretKeyID == "" {
		return openLegacySecret(bucketName, target.ID, target.SealedSecret)
	}

	encCtx, err := secretContext(bucketName, target.ID)
	if err != nil {
		return "", err
	}

	dek, err := sse.OpenDataKey(ctx, target.SecretKeyID, target.SealedSecretKey, encCtx)
	if err != nil {
		return "", fmt.Errorf("%w: open secret of target %s: %w", ErrSecretKMS, target.ID, err)
	}

	plain, err := crypto.EnvelopeOpen(dek, target.SealedSecret, secretAAD(bucketName, target.ID))
	if err != nil {
		return "", fmt.Errorf("open secret of target %s: %w", target.ID, err)
	}
	return string(plain), nil
}

// resolveSecret opens the target secret and moves a secret sealed with the master key to the
// KMS. A failed move keeps the old seal, which stays readable, and is retried on the next read.
func resolveSecret(ctx context.Context, bucketName string, target bucket.RemoteTarget) (string, error) {
	secret, err := openSecret(ctx, bucketName, target)
	if err != nil || target.SecretKeyID != "" {
		return secret, err
	}

	if err := migrateSecret(ctx, bucketName, target, secret); err != nil {
		log.Warn().Err(err).Str("bucket", bucketName).Str("target", target.ID).Msg("keep the master-key seal of a replication target secret")
	}
	return secret, nil
}

func migrateSecret(ctx context.Context, bucketName string, target bucket.RemoteTarget, secret string) error {
	sealed, err := sealSecret(ctx, bucketName, target.ID, secret)
	if err != nil {
		return err
	}

	previous := target.SealedSecret
	return bucket.UpdateRemoteTarget(bucketName, target.ID, func(t *bucket.RemoteTarget) bool {
		if t.SecretKeyID != "" || string(t.SealedSecret) != string(previous) {
			return false
		}
		sealed.applyTo(t)
		return true
	})
}

func legacySecretKEK() ([]byte, error) {
	master := config.MasterKey()
	if len(master) != crypto.KeySize {
		return nil, ErrMasterKeyMissing
	}
	return crypto.DeriveKey(master, []byte(secretKEKSalt), []byte(secretKEKInfo))
}

func openLegacySecret(bucketName, targetID string, sealed []byte) (string, error) {
	kek, err := legacySecretKEK()
	if err != nil {
		return "", err
	}

	plain, err := crypto.EnvelopeOpen(kek, sealed, secretAAD(bucketName, targetID))
	if err != nil {
		return "", fmt.Errorf("open secret of target %s: %w", targetID, err)
	}
	return string(plain), nil
}
