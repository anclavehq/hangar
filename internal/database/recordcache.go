package database

import (
	"sync"
	"sync/atomic"
)

const recordCacheMaxEntries = 4096

type recordInvalidator interface {
	invalidate(key []byte)
}

var (
	recordCachesMu sync.Mutex
	recordCaches   atomic.Pointer[[]recordInvalidator]
)

func registerRecordCache(c recordInvalidator) {
	recordCachesMu.Lock()
	defer recordCachesMu.Unlock()

	var caches []recordInvalidator
	if current := recordCaches.Load(); current != nil {
		caches = append(caches, *current...)
	}
	caches = append(caches, c)
	recordCaches.Store(&caches)
}

func invalidateCachedRecord(key []byte) {
	caches := recordCaches.Load()
	if caches == nil {
		return
	}
	for _, c := range *caches {
		c.invalidate(key)
	}
}

type cachedRecord[T any] struct {
	db      *PebbleDB
	version uint64
	valid   bool
	value   T
}

type RecordCache[T any] struct {
	mu      sync.RWMutex
	records map[string]*cachedRecord[T]
	size    atomic.Int64
}

func NewRecordCache[T any]() *RecordCache[T] {
	c := &RecordCache[T]{records: make(map[string]*cachedRecord[T])}
	registerRecordCache(c)
	return c
}

func (c *RecordCache[T]) Get(db *PebbleDB, key []byte, decode func([]byte) (T, error)) (T, error) {
	if value, ok := c.lookup(db, key); ok {
		return value, nil
	}

	entry, version := c.reserve(db, key)

	var value T
	raw, err := db.Get(key)
	if err != nil {
		return value, err
	}
	if value, err = decode(raw); err != nil {
		return value, err
	}

	c.fill(key, entry, version, value)
	return value, nil
}

func (c *RecordCache[T]) lookup(db *PebbleDB, key []byte) (T, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	entry := c.records[string(key)]
	if entry == nil || !entry.valid || entry.db != db {
		var zero T
		return zero, false
	}
	return entry.value, true
}

func (c *RecordCache[T]) reserve(db *PebbleDB, key []byte) (*cachedRecord[T], uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry := c.records[string(key)]
	if entry != nil && entry.db == db {
		return entry, entry.version
	}

	if entry == nil {
		c.evictOne()
	}
	entry = &cachedRecord[T]{db: db}
	c.records[string(key)] = entry
	c.size.Store(int64(len(c.records)))
	return entry, 0
}

func (c *RecordCache[T]) evictOne() {
	if len(c.records) < recordCacheMaxEntries {
		return
	}
	for k := range c.records {
		delete(c.records, k)
		return
	}
}

func (c *RecordCache[T]) fill(key []byte, entry *cachedRecord[T], version uint64, value T) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.records[string(key)] != entry || entry.version != version {
		return
	}
	entry.value = value
	entry.valid = true
}

func (c *RecordCache[T]) invalidate(key []byte) {
	if c.size.Load() == 0 {
		return
	}

	c.mu.RLock()
	_, cached := c.records[string(key)]
	c.mu.RUnlock()
	if !cached {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if entry := c.records[string(key)]; entry != nil {
		entry.version++
		entry.valid = false
	}
}
