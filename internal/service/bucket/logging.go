package bucket

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

var ErrLoggingNotFound = errors.New("logging configuration not found")

type LoggingConfig struct {
	TargetBucket string `json:"target_bucket"`
	TargetPrefix string `json:"target_prefix,omitempty"`
}

func loggingKey(bucket string) []byte {
	return []byte(fmt.Sprintf("logging:%s", bucket))
}

func PutLogging(bucket string, cfg *LoggingConfig) error {
	unlock := lockBucket(bucket)
	defer unlock()

	if _, err := GetBucket(bucket); err != nil {
		return err
	}
	if cfg.TargetBucket == "" {
		return fmt.Errorf("%w: target_bucket required", ErrInvalidArgument)
	}
	if _, err := GetBucket(cfg.TargetBucket); err != nil {
		if errors.Is(err, ErrBucketNotFound) {
			return fmt.Errorf("%w: target bucket %s does not exist", ErrInvalidArgument, cfg.TargetBucket)
		}
		return fmt.Errorf("load target bucket %s: %w", cfg.TargetBucket, err)
	}

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal logging: %w", err)
	}
	if err := db.Put(loggingKey(bucket), data); err != nil {
		return fmt.Errorf("store logging for bucket %s: %w", bucket, err)
	}

	invalidateLoggingCache(bucket)
	return nil
}

func GetLogging(bucket string) (*LoggingConfig, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	data, err := db.Get(loggingKey(bucket))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrLoggingNotFound
		}
		return nil, fmt.Errorf("get logging: %w", err)
	}
	var cfg LoggingConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("unmarshal logging: %w", err)
	}
	return &cfg, nil
}

func DeleteLogging(bucket string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	if err := db.Delete(loggingKey(bucket)); err != nil {
		return fmt.Errorf("delete logging for bucket %s: %w", bucket, err)
	}

	invalidateLoggingCache(bucket)
	return nil
}

const (
	loggingCacheTTL        = 10 * time.Second
	loggingFailureCacheTTL = time.Second
)

type loggingCacheEntry struct {
	cfg      *LoggingConfig
	err      error
	loadedAt time.Time
}

func (e loggingCacheEntry) isFresh() bool {
	ttl := loggingCacheTTL
	if e.err != nil {
		ttl = loggingFailureCacheTTL
	}
	return time.Since(e.loadedAt) < ttl
}

var (
	loggingCacheMu sync.RWMutex
	loggingCache   = map[string]loggingCacheEntry{}
)

func CachedLogging(bucket string) (*LoggingConfig, error) {
	loggingCacheMu.RLock()
	entry, ok := loggingCache[bucket]
	loggingCacheMu.RUnlock()

	if ok && entry.isFresh() {
		return entry.cfg, entry.err
	}

	cfg, err := GetLogging(bucket)
	if errors.Is(err, ErrLoggingNotFound) {
		cfg, err = nil, nil
	}
	if err != nil {
		err = fmt.Errorf("load logging for bucket %s: %w", bucket, err)
	}

	loggingCacheMu.Lock()
	loggingCache[bucket] = loggingCacheEntry{cfg: cfg, err: err, loadedAt: time.Now()}
	loggingCacheMu.Unlock()

	return cfg, err
}

func invalidateLoggingCache(bucket string) {
	loggingCacheMu.Lock()
	delete(loggingCache, bucket)
	loggingCacheMu.Unlock()
}
