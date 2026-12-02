package bucket

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

type ConfigurationKind string

const (
	ConfigurationAnalytics ConfigurationKind = "analytics"
	ConfigurationInventory ConfigurationKind = "inventory"
	ConfigurationMetrics   ConfigurationKind = "metrics"
)

const (
	MaxConfigurationsPerKind = 1000
	MaxConfigurationBytes    = 4 << 20
)

var (
	ErrConfigurationNotFound = errors.New("configuration not found")

	configurationIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
)

func configurationKey(kind ConfigurationKind, bucket string) []byte {
	return []byte("bucketcfg:" + string(kind) + ":" + bucket)
}

func configurationKeys(bucket string) [][]byte {
	kinds := []ConfigurationKind{ConfigurationAnalytics, ConfigurationInventory, ConfigurationMetrics}

	keys := make([][]byte, 0, len(kinds))
	for _, kind := range kinds {
		keys = append(keys, configurationKey(kind, bucket))
	}
	return keys
}

func ValidateConfigurationID(id string) error {
	if !configurationIDPattern.MatchString(id) {
		return fmt.Errorf("%w: the configuration id must be 1 to 64 letters, digits, dots, dashes or underscores", ErrInvalidArgument)
	}
	return nil
}

func loadConfigurations(kind ConfigurationKind, bucket string) (map[string]string, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	data, err := db.Get(configurationKey(kind, bucket))
	if errors.Is(err, pebble.ErrNotFound) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get %s configurations of bucket %s: %w", kind, bucket, err)
	}

	documents := map[string]string{}
	if err := json.Unmarshal(data, &documents); err != nil {
		return nil, fmt.Errorf("unmarshal %s configurations of bucket %s: %w", kind, bucket, err)
	}
	return documents, nil
}

func saveConfigurations(kind ConfigurationKind, bucket string, documents map[string]string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	if len(documents) == 0 {
		return db.Delete(configurationKey(kind, bucket))
	}

	data, err := json.Marshal(documents)
	if err != nil {
		return fmt.Errorf("marshal %s configurations of bucket %s: %w", kind, bucket, err)
	}
	return db.Put(configurationKey(kind, bucket), data)
}

func PutConfiguration(bucket string, kind ConfigurationKind, id string, document []byte) error {
	if err := ValidateConfigurationID(id); err != nil {
		return err
	}

	unlock := lockBucket(bucket)
	defer unlock()

	if _, err := GetBucket(bucket); err != nil {
		return err
	}

	documents, err := loadConfigurations(kind, bucket)
	if err != nil {
		return err
	}

	documents[id] = string(document)
	if len(documents) > MaxConfigurationsPerKind {
		return fmt.Errorf("%w: a bucket holds at most %d %s configurations", ErrInvalidArgument, MaxConfigurationsPerKind, kind)
	}

	total := 0
	for _, stored := range documents {
		total += len(stored)
	}
	if total > MaxConfigurationBytes {
		return fmt.Errorf("%w: the %s configurations of a bucket hold at most %d bytes", ErrInvalidArgument, kind, MaxConfigurationBytes)
	}

	return saveConfigurations(kind, bucket, documents)
}

func GetConfiguration(bucket string, kind ConfigurationKind, id string) ([]byte, error) {
	documents, err := loadConfigurations(kind, bucket)
	if err != nil {
		return nil, err
	}

	document, ok := documents[id]
	if !ok {
		return nil, ErrConfigurationNotFound
	}
	return []byte(document), nil
}

func ListConfigurations(bucket string, kind ConfigurationKind) ([][]byte, error) {
	documents, err := loadConfigurations(kind, bucket)
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(documents))
	for id := range documents {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	list := make([][]byte, 0, len(ids))
	for _, id := range ids {
		list = append(list, []byte(documents[id]))
	}
	return list, nil
}

func DeleteConfiguration(bucket string, kind ConfigurationKind, id string) error {
	unlock := lockBucket(bucket)
	defer unlock()

	documents, err := loadConfigurations(kind, bucket)
	if err != nil {
		return err
	}
	if _, ok := documents[id]; !ok {
		return ErrConfigurationNotFound
	}

	delete(documents, id)
	return saveConfigurations(kind, bucket, documents)
}
