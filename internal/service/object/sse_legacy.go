package object

import (
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/pkg/crypto"
)

const (
	hkdfInfoS3  = "hangar-sse-s3"
	hkdfInfoKMS = "hangar-sse-kms"
)

func legacyObjectKey(algo, keyID string, salt []byte) ([]byte, error) {
	switch algo {
	case SSEAlgoS3:
		master, err := legacyKeyringKey(keyID)
		if err != nil {
			return nil, err
		}
		return crypto.DeriveKey(master, salt, []byte(hkdfInfoS3))

	case SSEAlgoKMS:
		material, err := sse.KMSKeyMaterial(keyID)
		if err != nil {
			return nil, kmsError(err)
		}
		return crypto.DeriveKey(material, salt, []byte(hkdfInfoKMS))
	}

	return nil, ErrSSEAlgorithmInvalid
}

func legacyKeyringKey(id string) ([]byte, error) {
	master, err := sse.KeyBytes(id)
	if err != nil || len(master) == 0 {
		if bsErr := sse.Bootstrap(config.MasterKey()); bsErr != nil {
			return nil, ErrSSEMasterKeyMissing
		}
		master, err = sse.KeyBytes(id)
		if err != nil || len(master) == 0 {
			return nil, ErrSSEMasterKeyMissing
		}
	}
	return master, nil
}
