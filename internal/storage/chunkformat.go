package storage

import (
	"bytes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/pkg/crypto"
)

type ChunkLayout uint8

const (
	ChunkLayoutLegacy ChunkLayout = iota + 1
	ChunkLayoutV1
	ChunkLayoutV2
	ChunkLayoutV3
)

const currentChunkLayout = ChunkLayoutV3

const (
	chunkIDSuffixV1   = ".v1"
	chunkIDSuffixV2   = ".v2"
	chunkIDSuffixV3   = ".v3"
	chunkDigestHexLen = 64

	chunkV3DigestHexLen     = 2 * chunkChecksumLen
	chunkCollisionSep       = "-"
	maxChunkCollisionProbes = 32

	chunkShardSep       = "_s"
	chunkGeometrySep    = "_e"
	maxShardIndexDigits = 3

	chunkHeaderLen          = 5
	chunkVersionOffset      = 3
	chunkFlagsOffset        = 4
	chunkFlagZstd      byte = 1 << 0
	chunkFlagSealed    byte = 1 << 1
	chunkKnownFlags         = chunkFlagZstd | chunkFlagSealed

	minCompressionSavingDivisor = 8
	minSampleSavingDivisor      = 32
	compressionSampleBytes      = 64 << 10
)

var (
	chunkHeaderMagic = [chunkVersionOffset]byte{'H', 'G', 'C'}
	zstdFrameMagic   = []byte{0x28, 0xB5, 0x2F, 0xFD}

	ErrInvalidChunkID     = errors.New("invalid chunk id")
	ErrInvalidChunkHeader = errors.New("invalid chunk header")
)

func ParseChunkID(id string) (ChunkLayout, []byte, error) {
	if base, isV3 := strings.CutSuffix(id, chunkIDSuffixV3); isV3 {
		return parseV3ChunkID(id, base)
	}

	layout := ChunkLayoutLegacy
	hexDigest := id
	if len(id) > chunkDigestHexLen {
		switch id[chunkDigestHexLen:] {
		case chunkIDSuffixV1:
			layout = ChunkLayoutV1
		case chunkIDSuffixV2:
			layout = ChunkLayoutV2
		default:
			return 0, nil, fmt.Errorf("%w: %q", ErrInvalidChunkID, id)
		}
		hexDigest = id[:chunkDigestHexLen]
	}

	digest, err := decodeChunkDigest(id, hexDigest, chunkDigestHexLen)
	if err != nil {
		return 0, nil, err
	}
	return layout, digest, nil
}

func parseV3ChunkID(id, base string) (ChunkLayout, []byte, error) {
	hexDigest, probe, hasProbe := strings.Cut(base, chunkCollisionSep)
	if hasProbe && !isValidCollisionProbe(probe) {
		return 0, nil, fmt.Errorf("%w: %q", ErrInvalidChunkID, id)
	}

	digest, err := decodeChunkDigest(id, hexDigest, chunkV3DigestHexLen)
	if err != nil {
		return 0, nil, err
	}
	return ChunkLayoutV3, digest, nil
}

func isValidCollisionProbe(probe string) bool {
	if probe == "" || probe[0] == '0' || strings.Trim(probe, "0123456789") != "" {
		return false
	}

	n, err := strconv.Atoi(probe)
	return err == nil && n <= maxChunkCollisionProbes
}

func decodeChunkDigest(id, hexDigest string, hexLen int) ([]byte, error) {
	if len(hexDigest) != hexLen {
		return nil, fmt.Errorf("%w: %q", ErrInvalidChunkID, id)
	}

	digest := make([]byte, hexLen/2)
	if _, err := hex.Decode(digest, []byte(hexDigest)); err != nil {
		return nil, fmt.Errorf("%w: %q", ErrInvalidChunkID, id)
	}
	return digest, nil
}

func (l ChunkLayout) headerVersion() byte {
	switch l {
	case ChunkLayoutV2:
		return 2
	case ChunkLayoutV3:
		return 3
	default:
		return 1
	}
}

func framedLayoutOf(stored []byte) (ChunkLayout, error) {
	if len(stored) < chunkHeaderLen {
		return 0, ErrInvalidChunkHeader
	}

	for _, layout := range []ChunkLayout{ChunkLayoutV1, ChunkLayoutV2, ChunkLayoutV3} {
		if stored[chunkVersionOffset] == layout.headerVersion() {
			return layout, nil
		}
	}
	return 0, fmt.Errorf("%w: unknown version %d", ErrInvalidChunkHeader, stored[chunkVersionOffset])
}

func (l ChunkLayout) idSuffix() string {
	switch l {
	case ChunkLayoutV1:
		return chunkIDSuffixV1
	case ChunkLayoutV2:
		return chunkIDSuffixV2
	case ChunkLayoutV3:
		return chunkIDSuffixV3
	default:
		return ""
	}
}

func (l ChunkLayout) digest(data []byte) []byte {
	hasher := l.newHasher()
	_, _ = hasher.Write(data)
	return hasher.Sum(nil)
}

// ValidateChunkKey accepts a chunk id, alone or followed by a shard suffix: `_s<index>`, after
// `_e<data>-<parity>` for a shard of a cluster geometry other than its first.
func ValidateChunkKey(key string) error {
	id := key
	if idx := strings.LastIndex(key, chunkShardSep); idx >= 0 {
		if !isShardNumber(key[idx+len(chunkShardSep):]) {
			return fmt.Errorf("%w: %q", ErrInvalidChunkID, key)
		}
		id = key[:idx]

		if g := strings.LastIndex(id, chunkGeometrySep); g >= 0 {
			data, parity, ok := strings.Cut(id[g+len(chunkGeometrySep):], "-")
			if !ok || !isShardNumber(data) || !isShardNumber(parity) {
				return fmt.Errorf("%w: %q", ErrInvalidChunkID, key)
			}
			id = id[:g]
		}
	}

	if _, _, err := ParseChunkID(id); err != nil {
		return err
	}
	return nil
}

func isShardNumber(s string) bool {
	return s != "" && len(s) <= maxShardIndexDigits && strings.Trim(s, "0123456789") == ""
}

func localChunkPath(key string) (string, error) {
	if err := ValidateChunkKey(key); err != nil {
		return "", err
	}
	return config.ChunkHashToPath(key), nil
}

func IsValidChunkID(id string) bool {
	_, _, err := ParseChunkID(id)
	return err == nil
}

func chunkID(layout ChunkLayout, digest []byte) string {
	return hex.EncodeToString(digest) + layout.idSuffix()
}

func collisionChunkID(id string, probe int) string {
	if probe == 0 {
		return id
	}

	base := strings.TrimSuffix(id, chunkIDSuffixV3)
	return base + chunkCollisionSep + strconv.Itoa(probe) + chunkIDSuffixV3
}

func chunkHeader(layout ChunkLayout, flags byte) [chunkHeaderLen]byte {
	var h [chunkHeaderLen]byte
	copy(h[:], chunkHeaderMagic[:])
	h[chunkVersionOffset] = layout.headerVersion()
	h[chunkFlagsOffset] = flags
	return h
}

func parseChunkHeader(layout ChunkLayout, data []byte) (byte, error) {
	if len(data) < chunkHeaderLen || !bytes.Equal(data[:len(chunkHeaderMagic)], chunkHeaderMagic[:]) {
		return 0, ErrInvalidChunkHeader
	}
	if data[chunkVersionOffset] != layout.headerVersion() {
		return 0, fmt.Errorf("%w: version %d does not match chunk id", ErrInvalidChunkHeader, data[chunkVersionOffset])
	}

	flags := data[chunkFlagsOffset]
	if flags&^chunkKnownFlags != 0 {
		return 0, fmt.Errorf("%w: unknown flags %#x", ErrInvalidChunkHeader, flags)
	}

	return flags, nil
}

func compressionSaves(rawLen, compressedLen, minSavingDivisor int) bool {
	return compressedLen <= rawLen-rawLen/minSavingDivisor
}

func hasZstdMagic(data []byte) bool {
	return bytes.HasPrefix(data, zstdFrameMagic)
}

func decodeZstd(data []byte) ([]byte, error) {
	decoder := GetZstdDecoder()
	defer PutZstdDecoder(decoder)

	plain, err := decoder.DecodeAll(data, nil)
	if err != nil {
		return nil, fmt.Errorf("zstd decode: %w", err)
	}
	return plain, nil
}

func VerifyStoredChunk(id string, stored []byte) bool {
	layout, digest, err := ParseChunkID(id)
	if err != nil {
		return false
	}

	if layout == ChunkLayoutLegacy {
		return verifyLegacyChunk(digest, stored)
	}

	flags, err := parseChunkHeader(layout, stored)
	if err != nil {
		return false
	}

	if flags&chunkFlagSealed != 0 {
		return bytes.Equal(layout.digest(stored), digest)
	}

	body := stored[chunkHeaderLen:]
	if flags&chunkFlagZstd != 0 {
		plain, decErr := decodeZstd(body)
		if decErr != nil {
			return false
		}
		body = plain
	}

	return bytes.Equal(layout.digest(body), digest)
}

func verifyLegacyChunk(digest []byte, stored []byte) bool {
	if bytes.Equal(ChunkLayoutLegacy.digest(stored), digest) {
		return true
	}

	if !hasZstdMagic(stored) {
		return false
	}

	plain, err := decodeZstd(stored)
	if err != nil {
		return false
	}
	return bytes.Equal(ChunkLayoutLegacy.digest(plain), digest)
}

func decodeLegacyPlainChunk(digest []byte, stored []byte) ([]byte, error) {
	if !hasZstdMagic(stored) || bytes.Equal(ChunkLayoutLegacy.digest(stored), digest) {
		return stored, nil
	}
	return decodeZstd(stored)
}

func openFramedSealedChunk(layout ChunkLayout, stored []byte, aead cipher.AEAD, nonce []byte) ([]byte, error) {
	flags, err := parseChunkHeader(layout, stored)
	if err != nil {
		return nil, err
	}
	if flags&chunkFlagSealed == 0 {
		return nil, fmt.Errorf("%w: chunk is not sealed", ErrInvalidChunkHeader)
	}

	plain, err := aead.Open(nil, nonce, stored[chunkHeaderLen:], stored[:chunkHeaderLen])
	if err != nil {
		return nil, crypto.ErrAuthFailed
	}

	if flags&chunkFlagZstd == 0 {
		return plain, nil
	}
	return decodeZstd(plain)
}

func legacySealedPlaintext(plain []byte, expectedLen int64, compressionHint bool) ([]byte, error) {
	if !hasZstdMagic(plain) {
		return plain, nil
	}

	decoded, decErr := decodeZstd(plain)
	if expectedLen < 0 {
		if decErr == nil && compressionHint {
			return decoded, nil
		}
		return plain, nil
	}

	rawFits := int64(len(plain)) == expectedLen
	zstdFits := decErr == nil && int64(len(decoded)) == expectedLen

	switch {
	case rawFits && !zstdFits:
		return plain, nil
	case zstdFits && !rawFits:
		return decoded, nil
	case decErr == nil && compressionHint:
		return decoded, nil
	default:
		return plain, nil
	}
}
