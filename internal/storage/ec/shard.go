package ec

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
)

const (
	HeaderLen = 24

	shardVersion = 1

	versionOffset = 4
	kindOffset    = 5
	dataOffset    = 6
	parityOffset  = 8
	indexOffset   = 10
	lengthOffset  = 12
	crcOffset     = 20
)

var shardMagic = [4]byte{'H', 'G', 'S', 'H'}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

var ErrCorruptShard = errors.New("corrupt shard")

type Kind uint8

const (
	KindErasure Kind = 1
	KindReplica Kind = 2
)

// ShardHeader frames every shard a local drive set stores, so a reader can reject a damaged or
// misplaced file on its own instead of feeding it to a decode.
type ShardHeader struct {
	Kind       Kind
	Data       int
	Parity     int
	Index      int
	PayloadLen int64
}

func (h ShardHeader) validate() error {
	if h.Kind != KindErasure && h.Kind != KindReplica {
		return fmt.Errorf("%w: unknown kind %d", ErrCorruptShard, h.Kind)
	}
	if h.Data <= 0 || h.Parity <= 0 || h.Data+h.Parity > math.MaxUint16 {
		return fmt.Errorf("%w: bad geometry %d+%d", ErrCorruptShard, h.Data, h.Parity)
	}
	if h.Index < 0 || h.Index >= h.Data+h.Parity {
		return fmt.Errorf("%w: index %d outside %d shards", ErrCorruptShard, h.Index, h.Data+h.Parity)
	}
	if h.PayloadLen < 0 {
		return fmt.Errorf("%w: negative payload length", ErrCorruptShard)
	}
	return nil
}

// Frame returns the header to write in front of body.
func (h ShardHeader) Frame(body []byte) ([HeaderLen]byte, error) {
	var out [HeaderLen]byte
	if err := h.validate(); err != nil {
		return out, err
	}

	copy(out[:], shardMagic[:])
	out[versionOffset] = shardVersion
	out[kindOffset] = byte(h.Kind)
	binary.BigEndian.PutUint16(out[dataOffset:], uint16(h.Data))
	binary.BigEndian.PutUint16(out[parityOffset:], uint16(h.Parity))
	binary.BigEndian.PutUint16(out[indexOffset:], uint16(h.Index))
	binary.BigEndian.PutUint64(out[lengthOffset:], uint64(h.PayloadLen))
	binary.BigEndian.PutUint32(out[crcOffset:], shardChecksum(out[:crcOffset], body))
	return out, nil
}

// ParseHeader decodes a header without checking the body against it.
func ParseHeader(raw []byte) (ShardHeader, error) {
	if len(raw) < HeaderLen {
		return ShardHeader{}, fmt.Errorf("%w: %d bytes is shorter than a header", ErrCorruptShard, len(raw))
	}
	if [4]byte(raw[:4]) != shardMagic {
		return ShardHeader{}, fmt.Errorf("%w: bad magic", ErrCorruptShard)
	}
	if raw[versionOffset] != shardVersion {
		return ShardHeader{}, fmt.Errorf("%w: unknown version %d", ErrCorruptShard, raw[versionOffset])
	}

	payloadLen := binary.BigEndian.Uint64(raw[lengthOffset:])
	if payloadLen > math.MaxInt64 {
		return ShardHeader{}, fmt.Errorf("%w: payload length overflows", ErrCorruptShard)
	}

	h := ShardHeader{
		Kind:       Kind(raw[kindOffset]),
		Data:       int(binary.BigEndian.Uint16(raw[dataOffset:])),
		Parity:     int(binary.BigEndian.Uint16(raw[parityOffset:])),
		Index:      int(binary.BigEndian.Uint16(raw[indexOffset:])),
		PayloadLen: int64(payloadLen),
	}
	return h, h.validate()
}

// ParseShard checks a whole shard file and returns its header and body. Any mismatch is
// ErrCorruptShard: the caller treats the shard as missing.
func ParseShard(raw []byte) (ShardHeader, []byte, error) {
	h, err := ParseHeader(raw)
	if err != nil {
		return ShardHeader{}, nil, err
	}

	body := raw[HeaderLen:]
	if binary.BigEndian.Uint32(raw[crcOffset:]) != shardChecksum(raw[:crcOffset], body) {
		return ShardHeader{}, nil, fmt.Errorf("%w: checksum mismatch", ErrCorruptShard)
	}
	return h, body, nil
}

func shardChecksum(header, body []byte) uint32 {
	return crc32.Update(crc32.Checksum(header, castagnoli), castagnoli, body)
}
