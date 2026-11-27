package crc64nvme

import (
	"encoding/binary"
	"hash"
)

const (
	Size          = 8
	ReflectedPoly = 0x9a6c9329ac4bc9b5
)

var slicing8 = buildSlicing8()

func buildSlicing8() *[8][256]uint64 {
	var t [8][256]uint64

	for i := range 256 {
		crc := uint64(i)
		for range 8 {
			if crc&1 == 1 {
				crc = crc>>1 ^ ReflectedPoly
			} else {
				crc >>= 1
			}
		}
		t[0][i] = crc
	}

	for i := range 256 {
		crc := t[0][i]
		for j := 1; j < 8; j++ {
			crc = t[0][crc&0xff] ^ crc>>8
			t[j][i] = crc
		}
	}

	return &t
}

func Update(crc uint64, p []byte) uint64 {
	t := slicing8
	crc = ^crc

	for len(p) >= 8 {
		crc ^= binary.LittleEndian.Uint64(p)
		crc = t[7][crc&0xff] ^
			t[6][crc>>8&0xff] ^
			t[5][crc>>16&0xff] ^
			t[4][crc>>24&0xff] ^
			t[3][crc>>32&0xff] ^
			t[2][crc>>40&0xff] ^
			t[1][crc>>48&0xff] ^
			t[0][crc>>56]
		p = p[8:]
	}

	for _, b := range p {
		crc = t[0][byte(crc)^b] ^ crc>>8
	}

	return ^crc
}

func Checksum(p []byte) uint64 {
	return Update(0, p)
}

type digest struct {
	crc uint64
}

func New() hash.Hash64 {
	return &digest{}
}

func (d *digest) Size() int { return Size }

func (d *digest) BlockSize() int { return 1 }

func (d *digest) Reset() { d.crc = 0 }

func (d *digest) Write(p []byte) (int, error) {
	d.crc = Update(d.crc, p)
	return len(p), nil
}

func (d *digest) Sum64() uint64 { return d.crc }

func (d *digest) Sum(in []byte) []byte {
	return binary.BigEndian.AppendUint64(in, d.crc)
}
