package database

import (
	"path/filepath"
	"strings"
)

func ExtractFilenameFromKey(key string) string {
	const prefix = "metadata:"
	if len(key) <= len(prefix) {
		return ""
	}
	return key[len(prefix):]
}

func ExtractKeyFromFilename(filename string) string {
	return "metadata:" + filename
}

func GetChunkHashFromPath(fullPath, chunksPath string) string {
	if _, err := filepath.Rel(chunksPath, fullPath); err != nil {
		return ""
	}
	return ChunkIDOfKey(filepath.Base(fullPath))
}

// ChunkIDOfKey returns the chunk a stored key holds: the key itself for a whole chunk, without its
// shard suffix (`_s<index>`, after `_e<data>-<parity>` for a shard of a non-default geometry) for
// an erasure-coded shard.
func ChunkIDOfKey(key string) string {
	i := strings.LastIndex(key, "_s")
	if i <= 0 || !allDigits(key[i+2:]) {
		return key
	}
	id := key[:i]

	j := strings.LastIndex(id, "_e")
	if j <= 0 {
		return id
	}
	data, parity, ok := strings.Cut(id[j+2:], "-")
	if ok && allDigits(data) && allDigits(parity) {
		return id[:j]
	}
	return id
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
