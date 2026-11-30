package object

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"strconv"

	"github.com/anclavehq/hangar/internal/storage"
)

const (
	checksumAlgoCRC64NVME  = "crc64nvme"
	crc64NVMEReflectedPoly = 0x9a6c9329ac4bc9b5
	crc64Bits              = 64
)

func multipartChecksum(algo string, parts []*storage.MultipartPart) string {
	if algo == checksumAlgoCRC64NVME {
		return fullObjectCRC64NVME(parts)
	}
	return compositeChecksum(algo, parts)
}

func fullObjectCRC64NVME(parts []*storage.MultipartPart) string {
	if len(parts) == 0 {
		return ""
	}

	var combined uint64
	for _, p := range parts {
		if p.ChecksumAlgorithm != checksumAlgoCRC64NVME || p.ChecksumValue == "" {
			return ""
		}
		raw, err := base64.StdEncoding.DecodeString(p.ChecksumValue)
		if err != nil || len(raw) != crc64.Size {
			return ""
		}
		combined = crc64Combine(combined, binary.BigEndian.Uint64(raw), p.Size, crc64NVMEReflectedPoly)
	}

	out := make([]byte, crc64.Size)
	binary.BigEndian.PutUint64(out, combined)
	return base64.StdEncoding.EncodeToString(out)
}

type gf2Matrix [crc64Bits]uint64

func (m *gf2Matrix) times(vec uint64) uint64 {
	var sum uint64
	for i := 0; vec != 0; i, vec = i+1, vec>>1 {
		if vec&1 != 0 {
			sum ^= m[i]
		}
	}
	return sum
}

func (m *gf2Matrix) squareOf(src *gf2Matrix) {
	for i := range src {
		m[i] = src.times(src[i])
	}
}

func crc64Combine(crc1, crc2 uint64, len2 int64, poly uint64) uint64 {
	if len2 <= 0 {
		return crc1 ^ crc2
	}

	var even, odd gf2Matrix
	odd[0] = poly
	row := uint64(1)
	for i := 1; i < crc64Bits; i++ {
		odd[i] = row
		row <<= 1
	}

	even.squareOf(&odd)
	odd.squareOf(&even)

	for {
		even.squareOf(&odd)
		if len2&1 != 0 {
			crc1 = even.times(crc1)
		}
		len2 >>= 1
		if len2 == 0 {
			break
		}

		odd.squareOf(&even)
		if len2&1 != 0 {
			crc1 = odd.times(crc1)
		}
		len2 >>= 1
		if len2 == 0 {
			break
		}
	}

	return crc1 ^ crc2
}

func compositeChecksumHash(algo string) hash.Hash {
	switch algo {
	case "crc32":
		return crc32.NewIEEE()
	case "crc32c":
		return crc32.New(crc32.MakeTable(crc32.Castagnoli))
	case "sha1":
		return sha1.New()
	case "sha256":
		return sha256.New()
	}
	return nil
}

func compositeChecksum(algo string, parts []*storage.MultipartPart) string {
	h := compositeChecksumHash(algo)
	if h == nil || len(parts) == 0 {
		return ""
	}

	for _, p := range parts {
		if p.ChecksumAlgorithm != algo || p.ChecksumValue == "" {
			return ""
		}
		raw, err := base64.StdEncoding.DecodeString(p.ChecksumValue)
		if err != nil {
			return ""
		}
		h.Write(raw)
	}

	return base64.StdEncoding.EncodeToString(h.Sum(nil)) + "-" + strconv.Itoa(len(parts))
}
