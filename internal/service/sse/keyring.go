package sse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

const (
	defaultKeyID = "default"
	keyPrefix    = "ssekr:keys:"
)

var ErrKeyNotFound = errors.New("sse key not found")

type Key struct {
	ID        string `json:"id"`
	Bytes     []byte `json:"bytes"`
	CreatedAt int64  `json:"created_at"`
	Wrapped   bool   `json:"wrapped,omitempty"`
}

type KeyInfo struct {
	ID        string `json:"id"`
	CreatedAt int64  `json:"created_at"`
}

var mu sync.RWMutex

func storeKey(k *Key) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	wrapped, err := wrapKeyBytes(k.Bytes)
	if err != nil {
		return err
	}

	stored := Key{ID: k.ID, Bytes: wrapped, CreatedAt: k.CreatedAt, Wrapped: true}
	data, err := json.Marshal(&stored)
	if err != nil {
		return err
	}
	return db.Put([]byte(keyPrefix+k.ID), data)
}

func loadKey(id string) (*Key, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}
	data, err := db.Get([]byte(keyPrefix + id))
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrKeyNotFound
		}
		return nil, err
	}
	var k Key
	if err := json.Unmarshal(data, &k); err != nil {
		return nil, err
	}
	if k.Wrapped {
		plain, err := unwrapKeyBytes(k.Bytes)
		if err != nil {
			return nil, err
		}
		k.Bytes = plain
		k.Wrapped = false
	}
	return &k, nil
}

func Bootstrap(configMaster []byte) error {
	mu.Lock()
	defer mu.Unlock()

	if len(configMaster) == 0 {
		return nil
	}

	existing, err := loadKey(defaultKeyID)
	switch {
	case errors.Is(err, ErrKeyNotFound):
		k := &Key{ID: defaultKeyID, Bytes: append([]byte(nil), configMaster...), CreatedAt: time.Now().UnixMilli()}
		if err := storeKey(k); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if !bytes.Equal(existing.Bytes, configMaster) {
			existing.Bytes = append([]byte(nil), configMaster...)
			if err := storeKey(existing); err != nil {
				return err
			}
		}
	}

	return nil
}

func KeyBytes(id string) ([]byte, error) {
	mu.RLock()
	defer mu.RUnlock()

	if id == "" {
		id = defaultKeyID
	}
	k, err := loadKey(id)
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), k.Bytes...), nil
}

func List() ([]KeyInfo, error) {
	mu.RLock()
	defer mu.RUnlock()

	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	iter, err := db.NewIteratorWithPrefix([]byte(keyPrefix))
	if err != nil {
		return nil, err
	}
	defer iter.Close()

	var out []KeyInfo
	for iter.First(); iter.Valid(); iter.Next() {
		var k Key
		if err := json.Unmarshal(iter.Value(), &k); err != nil {
			continue
		}
		out = append(out, KeyInfo{ID: k.ID, CreatedAt: k.CreatedAt})
	}
	return out, nil
}
