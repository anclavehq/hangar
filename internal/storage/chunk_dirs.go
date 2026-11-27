package storage

import (
	"sync/atomic"

	"github.com/sowahq/hangar/internal/config"
)

const (
	chunkDirIDChars = 4
	chunkDirCount   = 1 << (4 * chunkDirIDChars)
)

type chunkDirBitmap struct {
	root string
	bits [chunkDirCount / 64]atomic.Uint64
}

type chunkDirCache struct {
	current atomic.Pointer[chunkDirBitmap]
}

var knownChunkDirs = &chunkDirCache{}

func (c *chunkDirCache) bitmap() *chunkDirBitmap {
	root := config.ChunksPath()

	current := c.current.Load()
	if current != nil && current.root == root {
		return current
	}

	fresh := &chunkDirBitmap{root: root}
	if c.current.CompareAndSwap(current, fresh) {
		return fresh
	}
	return c.current.Load()
}

func chunkDirIndex(id string) (int, bool) {
	if len(id) < chunkDirIDChars {
		return 0, false
	}

	index := 0
	for i := 0; i < chunkDirIDChars; i++ {
		v := lowerHexValues[id[i]]
		if v > 0x0f {
			return 0, false
		}
		index = index<<4 | int(v)
	}
	return index, true
}

func (c *chunkDirCache) contains(id string) bool {
	index, ok := chunkDirIndex(id)
	if !ok {
		return false
	}
	return c.bitmap().bits[index/64].Load()&(1<<(index%64)) != 0
}

func (c *chunkDirCache) remember(id string) {
	if index, ok := chunkDirIndex(id); ok {
		c.bitmap().bits[index/64].Or(1 << (index % 64))
	}
}

func (c *chunkDirCache) forget(id string) {
	if index, ok := chunkDirIndex(id); ok {
		c.bitmap().bits[index/64].And(^uint64(1 << (index % 64)))
	}
}
