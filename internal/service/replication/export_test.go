package replication

import (
	"context"
	"fmt"
	"time"

	"github.com/anclavehq/hangar/pkg/crypto"
)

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

func SetHealBudgetForTest(batch, scan int) func() {
	prevBatch, prevScan := healBatchVersions, healScanBudget
	healBatchVersions, healScanBudget = batch, scan
	return func() { healBatchVersions, healScanBudget = prevBatch, prevScan }
}

func HealPassForTest(ctx context.Context, s *Service, bucketName string) error {
	streams := s.streamsOf(bucketName, "")
	if len(streams) == 0 {
		return fmt.Errorf("no replication stream for %s", bucketName)
	}
	for _, st := range streams {
		if err := st.healPass(ctx); err != nil {
			return err
		}
	}
	return nil
}

func HealRetryAtForTest(grace time.Duration, attempts int64) time.Duration {
	s := &Service{cfg: Config{HealGrace: grace, Now: time.Now}}
	return time.Until(s.healRetryAt(attempts))
}
