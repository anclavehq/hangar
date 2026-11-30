package bucket

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

type NotificationRule struct {
	ID       string   `json:"id"`
	TargetID string   `json:"target_id"`
	Events   []string `json:"events"`
	Prefix   string   `json:"prefix,omitempty"`
	Suffix   string   `json:"suffix,omitempty"`
}

type NotificationConfiguration struct {
	Rules []NotificationRule `json:"rules"`
}

var (
	cachedNotifications          = database.NewRecordCache[NotificationConfiguration]()
	errNotificationRecordCorrupt = errors.New("stored notification configuration is malformed")
)

func notificationKey(bucket string) []byte {
	return []byte("notification:" + bucket)
}

func PutNotification(name string, cfg NotificationConfiguration) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	unlock := lockBucket(name)
	defer unlock()

	info, err := GetBucket(name)
	if err != nil {
		return err
	}

	replicating, err := replicationEmitsEvents(name)
	if err != nil {
		return err
	}

	info.EmitEvents = len(cfg.Rules) > 0 || replicating
	info.UpdatedAt = time.Now().UnixMilli()

	infoData, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("marshal bucket %s: %w", name, err)
	}

	ops := []database.BatchOp{{Key: bucketKey(name), Value: infoData}}
	if len(cfg.Rules) == 0 {
		ops = append(ops, database.BatchOp{Key: notificationKey(name), Delete: true})
	} else {
		cfgData, err := json.Marshal(cfg)
		if err != nil {
			return fmt.Errorf("marshal notification configuration of %s: %w", name, err)
		}
		ops = append(ops, database.BatchOp{Key: notificationKey(name), Value: cfgData})
	}

	if err := db.ApplyBatch(ops); err != nil {
		return fmt.Errorf("store notification configuration of %s: %w", name, err)
	}
	bumpEventSettings()
	return nil
}

func GetNotification(name string) (NotificationConfiguration, error) {
	db := database.LocalStore()
	if db == nil {
		return NotificationConfiguration{}, fmt.Errorf("database not initialized")
	}

	cfg, err := cachedNotifications.Get(db, notificationKey(name), decodeNotification)
	switch {
	case err == nil:
		return cfg, nil
	case errors.Is(err, pebble.ErrNotFound):
		return NotificationConfiguration{}, nil
	default:
		return NotificationConfiguration{}, fmt.Errorf("load notification configuration of %s: %w", name, err)
	}
}

func decodeNotification(data []byte) (NotificationConfiguration, error) {
	var cfg NotificationConfiguration
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%w: %w", errNotificationRecordCorrupt, err)
	}
	return cfg, nil
}
