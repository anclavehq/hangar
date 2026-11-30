package object

import "github.com/anclavehq/hangar/internal/storage"

type ChunkPosition struct {
	Index  int
	Offset int64
}

func LocateChunk(m *storage.Metadatas, offset, configuredChunkSize int64) ChunkPosition {
	fromStart := ChunkPosition{Index: 0, Offset: offset}
	configuredChunkSize = effectiveChunkSize(m, configuredChunkSize)

	parts, ok := objectPartSizes(m)
	if !ok {
		return fromStart
	}

	counts, ok := objectPartChunkCounts(m, parts, configuredChunkSize)
	if !ok {
		return fromStart
	}

	firstChunk := 0
	var partStart int64
	last := len(parts) - 1

	for i, size := range parts {
		if offset < partStart+size || i == last {
			return locateInPart(firstChunk, counts[i], size, offset-partStart, configuredChunkSize)
		}

		firstChunk += counts[i]
		partStart += size
	}

	return fromStart
}

func chunkPlainLength(m *storage.Metadatas, chunkIdx int, configuredChunkSize int64) int64 {
	const unknown = -1

	parts, ok := objectPartSizes(m)
	if !ok {
		return unknown
	}

	chunkSize := effectiveChunkSize(m, configuredChunkSize)
	counts, ok := objectPartChunkCounts(m, parts, chunkSize)
	if !ok {
		return unknown
	}

	firstChunk := 0
	for i, size := range parts {
		if chunkIdx >= firstChunk+counts[i] {
			firstChunk += counts[i]
			continue
		}

		if counts[i] == 1 {
			return size
		}

		partChunk, ok := partChunkSize(counts[i], size, chunkSize)
		if !ok {
			return unknown
		}

		return min(partChunk, size-int64(chunkIdx-firstChunk)*partChunk)
	}

	return unknown
}

func effectiveChunkSize(m *storage.Metadatas, configuredChunkSize int64) int64 {
	if m.ChunkSize > 0 {
		return m.ChunkSize
	}
	return configuredChunkSize
}

func objectPartSizes(m *storage.Metadatas) ([]int64, bool) {
	if len(m.PartSizes) == 0 {
		return []int64{m.Size}, true
	}

	var total int64
	for _, size := range m.PartSizes {
		if size < 0 {
			return nil, false
		}
		total += size
	}

	return m.PartSizes, total == m.Size
}

func objectPartChunkCounts(m *storage.Metadatas, parts []int64, chunkSize int64) ([]int, bool) {
	total := len(m.ChunkHashes)

	if len(m.SSEPartChunkCounts) == len(parts) {
		if consistentChunkCounts(m.SSEPartChunkCounts, parts, total) {
			return m.SSEPartChunkCounts, true
		}
		return nil, false
	}

	if len(parts) == 1 {
		counts := []int{total}
		return counts, consistentChunkCounts(counts, parts, total)
	}

	if chunkSize <= 0 {
		return nil, false
	}

	counts := make([]int, len(parts))
	for i, size := range parts {
		counts[i] = int(ceilDiv(size, chunkSize))
	}

	return counts, consistentChunkCounts(counts, parts, total)
}

func consistentChunkCounts(counts []int, parts []int64, total int) bool {
	sum := 0
	for i, count := range counts {
		if count < 0 || (parts[i] == 0) != (count == 0) || int64(count) > parts[i] {
			return false
		}
		sum += count
	}

	return sum == total
}

func locateInPart(firstChunk, chunkCount int, partSize, localOffset, configuredChunkSize int64) ChunkPosition {
	fromPartStart := ChunkPosition{Index: firstChunk, Offset: localOffset}

	if chunkCount <= 1 {
		return fromPartStart
	}

	chunkSize, ok := partChunkSize(chunkCount, partSize, configuredChunkSize)
	if !ok {
		return fromPartStart
	}

	idx := localOffset / chunkSize
	if idx >= int64(chunkCount) {
		idx = int64(chunkCount - 1)
	}

	return ChunkPosition{Index: firstChunk + int(idx), Offset: localOffset - idx*chunkSize}
}

func partChunkSize(chunkCount int, partSize, configuredChunkSize int64) (int64, bool) {
	count := int64(chunkCount)

	if configuredChunkSize > 0 && ceilDiv(partSize, configuredChunkSize) == count {
		return configuredChunkSize, true
	}

	smallest := ceilDiv(partSize, count)
	largest := (partSize - 1) / (count - 1)
	if smallest == largest {
		return smallest, true
	}

	return 0, false
}

func ceilDiv(a, b int64) int64 {
	return (a + b - 1) / b
}
