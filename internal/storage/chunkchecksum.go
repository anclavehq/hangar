package storage

import (
	"encoding/binary"
	"hash/crc32"
)

const chunkChecksumLen = 16

var castagnoliTable = crc32.MakeTable(crc32.Castagnoli)

type chunkChecksum struct {
	castagnoli uint32
	ieee       uint32
	size       uint64
}

func (c *chunkChecksum) Write(p []byte) (int, error) {
	c.castagnoli = crc32.Update(c.castagnoli, castagnoliTable, p)
	c.ieee = crc32.Update(c.ieee, crc32.IEEETable, p)
	c.size += uint64(len(p))
	return len(p), nil
}

func (c *chunkChecksum) Sum(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, c.castagnoli)
	b = binary.BigEndian.AppendUint32(b, c.ieee)
	return binary.BigEndian.AppendUint64(b, c.size)
}

func (c *chunkChecksum) Reset() {
	*c = chunkChecksum{}
}

func (*chunkChecksum) Size() int {
	return chunkChecksumLen
}

func (*chunkChecksum) BlockSize() int {
	return 1
}
