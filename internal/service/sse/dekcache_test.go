package sse

import (
	"bytes"
	"testing"
	"time"
)

type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }

func TestDataKeyCache(t *testing.T) {
	keyA := dataKeyCacheKey("k", []byte("sealed-a"), []byte("ctx"))
	keyB := dataKeyCacheKey("k", []byte("sealed-b"), []byte("ctx"))
	keyC := dataKeyCacheKey("k", []byte("sealed-c"), []byte("ctx"))

	tests := []struct {
		name string
		run  func(t *testing.T, c *dataKeyCache, clock *fakeClock)
	}{
		{name: "hit returns a copy", run: func(t *testing.T, c *dataKeyCache, _ *fakeClock) {
			c.put(keyA, []byte("plain"))
			got, ok := c.get(keyA)
			if !ok || !bytes.Equal(got, []byte("plain")) {
				t.Fatalf("got=%q ok=%v", got, ok)
			}
			got[0] = 'X'
			again, _ := c.get(keyA)
			if !bytes.Equal(again, []byte("plain")) {
				t.Fatal("caller mutation reached the cache")
			}
		}},
		{name: "expires after ttl", run: func(t *testing.T, c *dataKeyCache, clock *fakeClock) {
			c.put(keyA, []byte("plain"))
			clock.now = clock.now.Add(time.Minute)
			if _, ok := c.get(keyA); ok {
				t.Fatal("expired entry served")
			}
		}},
		{name: "evicts least recently used", run: func(t *testing.T, c *dataKeyCache, _ *fakeClock) {
			c.put(keyA, []byte("a"))
			c.put(keyB, []byte("b"))
			c.get(keyA)
			c.put(keyC, []byte("c"))
			if _, ok := c.get(keyB); ok {
				t.Fatal("least recently used entry kept")
			}
			if _, ok := c.get(keyA); !ok {
				t.Fatal("recently used entry evicted")
			}
		}},
		{name: "context is part of the key", run: func(t *testing.T, c *dataKeyCache, _ *fakeClock) {
			c.put(keyA, []byte("a"))
			if _, ok := c.get(dataKeyCacheKey("k", []byte("sealed-a"), []byte("other"))); ok {
				t.Fatal("entry served for a different encryption context")
			}
		}},
		{name: "purge drops everything", run: func(t *testing.T, c *dataKeyCache, _ *fakeClock) {
			c.put(keyA, []byte("a"))
			c.purge()
			if _, ok := c.get(keyA); ok {
				t.Fatal("entry survived purge")
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clock := &fakeClock{now: time.Unix(1000, 0)}
			tt.run(t, newDataKeyCache(30*time.Second, 2, clock.Now), clock)
		})
	}
}
