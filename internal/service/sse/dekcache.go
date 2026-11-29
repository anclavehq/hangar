package sse

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"sync"
	"time"
)

const (
	dataKeyCacheTTL     = 5 * time.Minute
	dataKeyCacheEntries = 4096
)

type dataKeyHash [sha256.Size]byte

type dataKeyEntry struct {
	hash      dataKeyHash
	plaintext []byte
	expiresAt time.Time
}

type dataKeyCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	limit   int
	now     func() time.Time
	order   *list.List
	entries map[dataKeyHash]*list.Element
}

var dataKeys = newDataKeyCache(dataKeyCacheTTL, dataKeyCacheEntries, time.Now)

func newDataKeyCache(ttl time.Duration, limit int, now func() time.Time) *dataKeyCache {
	return &dataKeyCache{ttl: ttl, limit: limit, now: now}
}

func dataKeyCacheKey(keyID string, sealed, encryptionContext []byte) dataKeyHash {
	h := sha256.New()
	for _, part := range [][]byte{[]byte(keyID), sealed, encryptionContext} {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(part)))
		h.Write(size[:])
		h.Write(part)
	}

	var out dataKeyHash
	h.Sum(out[:0])
	return out
}

func (c *dataKeyCache) get(hash dataKeyHash) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	el, ok := c.entries[hash]
	if !ok {
		return nil, false
	}

	entry := el.Value.(*dataKeyEntry)
	if !c.now().Before(entry.expiresAt) {
		c.remove(el)
		return nil, false
	}

	c.order.MoveToFront(el)
	return append([]byte(nil), entry.plaintext...), true
}

func (c *dataKeyCache) put(hash dataKeyHash, plaintext []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.entries == nil {
		c.entries = make(map[dataKeyHash]*list.Element)
		c.order = list.New()
	}

	expiresAt := c.now().Add(c.ttl)
	if el, ok := c.entries[hash]; ok {
		entry := el.Value.(*dataKeyEntry)
		entry.plaintext = append([]byte(nil), plaintext...)
		entry.expiresAt = expiresAt
		c.order.MoveToFront(el)
		return
	}

	entry := &dataKeyEntry{hash: hash, plaintext: append([]byte(nil), plaintext...), expiresAt: expiresAt}
	c.entries[hash] = c.order.PushFront(entry)

	for c.order.Len() > c.limit {
		c.remove(c.order.Back())
	}
}

func (c *dataKeyCache) remove(el *list.Element) {
	entry := c.order.Remove(el).(*dataKeyEntry)
	clear(entry.plaintext)
	delete(c.entries, entry.hash)
}

func (c *dataKeyCache) purge() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.order == nil {
		return
	}
	for el := c.order.Front(); el != nil; el = el.Next() {
		clear(el.Value.(*dataKeyEntry).plaintext)
	}
	c.entries = nil
	c.order = nil
}
