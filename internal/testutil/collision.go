package testutil

import (
	"bytes"
	"hash/crc32"
	"testing"
)

const (
	collisionTailBytes = 16
	collisionTailBits  = collisionTailBytes * 8
)

var castagnoliTable = crc32.MakeTable(crc32.Castagnoli)

type bitSet [collisionTailBits / 64]uint64

func (b *bitSet) flip(bit int) {
	b[bit/64] ^= 1 << (bit % 64)
}

func (b *bitSet) has(bit int) bool {
	return b[bit/64]&(1<<(bit%64)) != 0
}

func (b *bitSet) xor(other bitSet) {
	for i := range b {
		b[i] ^= other[i]
	}
}

type basisVector struct {
	value  uint64
	flips  bitSet
	filled bool
}

func crcPair(data []byte) uint64 {
	return uint64(crc32.Checksum(data, castagnoliTable))<<32 | uint64(crc32.ChecksumIEEE(data))
}

func CollidingChunk(t testing.TB, plain []byte) []byte {
	t.Helper()

	if len(plain) < collisionTailBytes {
		t.Fatalf("colliding chunk needs at least %d bytes, got %d", collisionTailBytes, len(plain))
	}

	flips := crcKernelFlips(t)

	twin := bytes.Clone(plain)
	tail := twin[len(twin)-collisionTailBytes:]
	for bit := 0; bit < collisionTailBits; bit++ {
		if flips.has(bit) {
			tail[bit/8] ^= 1 << (bit % 8)
		}
	}

	if bytes.Equal(twin, plain) || crcPair(twin) != crcPair(plain) {
		t.Fatal("crafted chunk does not collide")
	}
	return twin
}

func crcKernelFlips(t testing.TB) bitSet {
	t.Helper()

	zero := make([]byte, collisionTailBytes)
	origin := crcPair(zero)

	var basis [64]basisVector
	for bit := 0; bit < collisionTailBits; bit++ {
		probe := make([]byte, collisionTailBytes)
		probe[bit/8] = 1 << (bit % 8)

		value := crcPair(probe) ^ origin
		var flips bitSet
		flips.flip(bit)

		for pivot := 63; pivot >= 0 && value != 0; pivot-- {
			if value&(1<<pivot) == 0 || !basis[pivot].filled {
				continue
			}
			value ^= basis[pivot].value
			flips.xor(basis[pivot].flips)
		}

		if value == 0 {
			return flips
		}

		pivot := 63
		for value&(1<<pivot) == 0 {
			pivot--
		}
		basis[pivot] = basisVector{value: value, flips: flips, filled: true}
	}

	t.Fatal("no crc kernel vector found")
	return bitSet{}
}
