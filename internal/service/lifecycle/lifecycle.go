package lifecycle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/phuslu/log"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/service/bucket"
	"github.com/sowahq/hangar/internal/service/object"
	"github.com/sowahq/hangar/internal/storage"
)

type Stats struct {
	BucketsScanned       int
	ObjectsExpired       int
	DeleteMarkersRemoved int
	MultipartsAborted    int
}

var (
	mu       sync.Mutex
	lastTick time.Time

	clusterLeaderCheck func() bool
)

func SetClusterLeaderCheck(fn func() bool) {
	clusterLeaderCheck = fn
}

func now() time.Time { return time.Now() }

func Run(ctx context.Context) (*Stats, error) {
	stats := &Stats{}

	res, err := bucket.ListBuckets()
	if err != nil {
		return stats, err
	}

	for _, b := range res.Buckets {
		if ctx != nil && ctx.Err() != nil {
			return stats, ctx.Err()
		}

		cfg, err := bucket.GetLifecycle(b.Name)
		if err != nil {
			continue
		}

		stats.BucketsScanned++

		if err := expireObjects(ctx, b.Name, cfg, stats); err != nil {
			log.Error().Err(err).Str("bucket", b.Name).Msg("lifecycle expire failed")
		}

		if err := abortStaleMultiparts(b.Name, cfg, stats); err != nil {
			log.Error().Err(err).Str("bucket", b.Name).Msg("lifecycle abort mpu failed")
		}
	}

	mu.Lock()
	lastTick = now()
	mu.Unlock()

	return stats, nil
}

const expiryPageSize = 1000

func expireObjects(ctx context.Context, bucketName string, cfg *bucket.LifecycleConfiguration, stats *Stats) error {
	if !hasEnabledRule(cfg, (*bucket.LifecycleRule).HasExpiration) {
		return nil
	}

	var cursor []byte

	for {
		candidates, next, err := scanExpiryCandidates(bucketName, cfg, cursor, expiryPageSize)
		if err != nil {
			return err
		}

		if err := expireCandidates(ctx, bucketName, cfg, candidates, stats); err != nil {
			return err
		}

		if next == nil {
			return nil
		}
		cursor = next
	}
}

func expireCandidates(ctx context.Context, bucketName string, cfg *bucket.LifecycleConfiguration, candidates []string, stats *Stats) error {
	for _, key := range candidates {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}

		outcome, err := expireIfStillDue(bucketName, key, cfg)
		if err != nil {
			log.Warn().Err(err).Str("bucket", bucketName).Str("key", key).Msg("lifecycle delete failed")
			continue
		}

		switch outcome {
		case outcomeObjectExpired:
			stats.ObjectsExpired++
		case outcomeDeleteMarkerRemoved:
			stats.DeleteMarkersRemoved++
		}
	}

	return nil
}

func scanExpiryCandidates(bucketName string, cfg *bucket.LifecycleConfiguration, cursor []byte, limit int) ([]string, []byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, nil, nil
	}

	prefix := []byte("metadata:" + bucketName + "/")
	iter, err := db.NewIteratorWithPrefix(prefix)
	if err != nil {
		return nil, nil, fmt.Errorf("scan expiry candidates in %s: %w", bucketName, err)
	}
	defer iter.Close()

	start := prefix
	if cursor != nil {
		start = cursor
	}

	var keys []string
	for iter.SeekGE(start); iter.Valid(); iter.Next() {
		k := iter.Key()
		if !bytes.HasPrefix(k, prefix) {
			break
		}

		if len(keys) == limit {
			return keys, bytes.Clone(k), nil
		}

		m, err := storage.DecodeMetadata(iter.Value())
		if err != nil {
			continue
		}
		if isDue(cfg, m, now()) {
			keys = append(keys, m.Key)
		}
	}
	return keys, nil, nil
}

type expiryOutcome int

const (
	outcomeSkipped expiryOutcome = iota
	outcomeObjectExpired
	outcomeDeleteMarkerRemoved
)

func expireIfStillDue(bucketName, key string, cfg *bucket.LifecycleConfiguration) (expiryOutcome, error) {
	current, err := storage.GetMetadataFromBucket(bucketName, key)
	if errors.Is(err, storage.ErrMetadataNotFound) {
		return outcomeSkipped, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("revalidate %s/%s: %w", bucketName, key, err)
	}

	at := now()
	if !isDue(cfg, current, at) {
		return outcomeSkipped, nil
	}
	if current.IsDeleteMarker {
		return removeExpiredDeleteMarker(bucketName, current, cfg, at)
	}

	stillDue := func(m *storage.Metadatas) bool { return m != nil && isDue(cfg, m, at) }
	_, err = object.DeleteObject(&object.DeleteObjectRequest{Bucket: bucketName, Key: key, OnlyIf: stillDue})
	if errors.Is(err, object.ErrPreconditionFailed) || errors.Is(err, object.ErrObjectNotFound) {
		return outcomeSkipped, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("expire %s/%s: %w", bucketName, key, err)
	}
	return outcomeObjectExpired, nil
}

func removeExpiredDeleteMarker(bucketName string, marker *storage.Metadatas, cfg *bucket.LifecycleConfiguration, at time.Time) (expiryOutcome, error) {
	hasOthers, err := storage.HasOtherObjectVersions(bucketName, marker.Key, marker.VersionID)
	if err != nil {
		return outcomeSkipped, fmt.Errorf("check versions behind delete marker %s/%s: %w", bucketName, marker.Key, err)
	}
	if hasOthers {
		return outcomeSkipped, nil
	}

	stillSameMarker := func(m *storage.Metadatas) bool {
		return m != nil && m.IsDeleteMarker && m.VersionID == marker.VersionID && isDue(cfg, m, at)
	}
	_, err = object.DeleteObject(&object.DeleteObjectRequest{
		Bucket:    bucketName,
		Key:       marker.Key,
		VersionID: marker.VersionID,
		OnlyIf:    stillSameMarker,
	})
	if errors.Is(err, object.ErrPreconditionFailed) || errors.Is(err, object.ErrObjectNotFound) {
		return outcomeSkipped, nil
	}
	if err != nil {
		return outcomeSkipped, fmt.Errorf("remove delete marker %s/%s: %w", bucketName, marker.Key, err)
	}
	return outcomeDeleteMarkerRemoved, nil
}

func isDue(cfg *bucket.LifecycleConfiguration, m *storage.Metadatas, at time.Time) bool {
	age := at.Sub(time.UnixMilli(m.CreatedAt))

	for i := range cfg.Rules {
		r := &cfg.Rules[i]
		if !r.Enabled || !r.MatchesObject(m) {
			continue
		}

		if m.IsDeleteMarker && deleteMarkerDue(r, age) {
			return true
		}
		if !m.IsDeleteMarker && objectDue(r, age, at) {
			return true
		}
	}
	return false
}

func objectDue(r *bucket.LifecycleRule, age time.Duration, at time.Time) bool {
	if r.ExpirationDays > 0 && age >= daysToDuration(r.ExpirationDays) {
		return true
	}
	return r.ExpirationDate != nil && !at.Before(*r.ExpirationDate)
}

func deleteMarkerDue(r *bucket.LifecycleRule, age time.Duration) bool {
	if r.ExpiredObjectDeleteMarker {
		return true
	}
	return r.ExpirationDays > 0 && age >= daysToDuration(r.ExpirationDays)
}

func hasEnabledRule(cfg *bucket.LifecycleConfiguration, wants func(*bucket.LifecycleRule) bool) bool {
	for i := range cfg.Rules {
		if cfg.Rules[i].Enabled && wants(&cfg.Rules[i]) {
			return true
		}
	}
	return false
}

func daysToDuration(days int) time.Duration {
	return time.Duration(days) * 24 * time.Hour
}

func abortStaleMultiparts(bucketName string, cfg *bucket.LifecycleConfiguration, stats *Stats) error {
	maxDays := 0
	for _, r := range cfg.Rules {
		if r.Enabled && r.AbortMultipartAfterDays > maxDays {
			maxDays = r.AbortMultipartAfterDays
		}
	}
	if maxDays <= 0 {
		return nil
	}

	cutoff := now().Add(-time.Duration(maxDays) * 24 * time.Hour).UnixMilli()

	headers, err := storage.ScanBucketMultiparts(bucketName)
	if err != nil {
		return err
	}

	for _, h := range headers {
		if h.CreatedAt >= cutoff {
			continue
		}
		if err := object.AbortMultipart(&object.AbortMultipartRequest{Bucket: h.Bucket, Key: h.Key, UploadID: h.UploadID}); err != nil {
			log.Warn().Err(err).Str("bucket", h.Bucket).Str("upload_id", h.UploadID).Msg("lifecycle abort mpu failed")
			continue
		}
		stats.MultipartsAborted++
	}

	return nil
}

func StartScheduled(ctx context.Context, done chan<- struct{}) {
	defer close(done)

	if !config.LifecycleEnabled() {
		log.Info().Msg("Lifecycle scheduler disabled")
		return
	}

	hours := config.LifecycleIntervalHours()
	if hours <= 0 {
		hours = 24
	}
	interval := time.Duration(hours) * time.Hour
	log.Info().Dur("interval", interval).Msg("Starting lifecycle scheduler")

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Info().Msg("Stopping lifecycle scheduler")
			return
		case <-ticker.C:
			if cl := clusterLeaderCheck; cl != nil && !cl() {
				log.Debug().Msg("Skipping lifecycle: not cluster GC leader")
				continue
			}
			stats, err := Run(ctx)
			if err != nil {
				log.Error().Err(err).Msg("Lifecycle run failed")
				continue
			}
			log.Info().Int("expired", stats.ObjectsExpired).Int("aborted_mpu", stats.MultipartsAborted).Msg("Lifecycle run completed")
		}
	}
}

func LastTick() time.Time {
	mu.Lock()
	defer mu.Unlock()
	return lastTick
}
