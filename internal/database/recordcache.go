package database

import (
	"bytes"
	"sync"
)

const recordCacheMaxEntries = 4096

type cachedRecord[T any] struct {
	db         *PebbleDB
	generation uint64
	raw        []byte
	value      T
}

type RecordCache[T any] struct {
	mu      sync.RWMutex
	records map[string]cachedRecord[T]
}

func NewRecordCache[T any]() *RecordCache[T] {
	return &RecordCache[T]{records: make(map[string]cachedRecord[T])}
}

func (c *RecordCache[T]) Get(db *PebbleDB, key []byte, decode func([]byte) (T, error)) (T, error) {
	generation := db.WriteGeneration()

	c.mu.RLock()
	cached, ok := c.records[string(key)]
	c.mu.RUnlock()

	if ok && cached.db == db && cached.generation == generation {
		return cached.value, nil
	}

	var value T
	raw, err := db.Get(key)
	if err != nil {
		return value, err
	}

	if ok && bytes.Equal(cached.raw, raw) {
		value = cached.value
	} else if value, err = decode(raw); err != nil {
		return value, err
	}

	c.mu.Lock()
	if len(c.records) >= recordCacheMaxEntries {
		clear(c.records)
	}
	c.records[string(key)] = cachedRecord[T]{db: db, generation: generation, raw: raw, value: value}
	c.mu.Unlock()

	return value, nil
}
