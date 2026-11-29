package replication

import "github.com/sowahq/hangar/pkg/crypto"

func SetMultipartLimitsForTest(threshold, part int64) func() {
	prevThreshold, prevPart := multipartThreshold, minPartSize
	multipartThreshold, minPartSize = threshold, part
	return func() { multipartThreshold, minPartSize = prevThreshold, prevPart }
}

func SetResyncBatchForTest(versions int) func() {
	prev := resyncBatchVersions
	resyncBatchVersions = versions
	return func() { resyncBatchVersions = prev }
}

func SealLegacySecretForTest(bucketName, targetID, secret string) ([]byte, error) {
	kek, err := legacySecretKEK()
	if err != nil {
		return nil, err
	}
	return crypto.EnvelopeSeal(kek, []byte(secret), secretAAD(bucketName, targetID))
}
