package storage

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"

	"github.com/zeebo/blake3"
)

var ErrChunkNotStreamable = errors.New("chunk format cannot be verified as a stream")

func VerifyStoredChunkStream(id string, stored io.ReadSeeker) (bool, error) {
	layout, digest, err := ParseChunkID(id)
	if err != nil {
		return false, nil
	}

	switch layout {
	case ChunkLayoutLegacy:
		return verifyLegacyChunkStream(digest, stored)
	case ChunkLayoutV1, ChunkLayoutV2, ChunkLayoutV3:
		return verifyFramedChunkStream(layout, digest, stored)
	default:
		return false, ErrChunkNotStreamable
	}
}

func (l ChunkLayout) newHasher() hash.Hash {
	switch l {
	case ChunkLayoutV2:
		return sha256.New()
	case ChunkLayoutV3:
		return &chunkChecksum{}
	default:
		return blake3.New()
	}
}

func verifyLegacyChunkStream(digest []byte, stored io.ReadSeeker) (bool, error) {
	matches, err := hashStreamMatches(ChunkLayoutLegacy, digest, nil, stored)
	if err != nil || matches {
		return matches, err
	}

	if _, err := stored.Seek(0, io.SeekStart); err != nil {
		return false, fmt.Errorf("rewind chunk: %w", err)
	}

	magic := make([]byte, len(zstdFrameMagic))
	if _, err := io.ReadFull(stored, magic); err != nil || !bytes.Equal(magic, zstdFrameMagic) {
		return false, nil
	}

	if _, err := stored.Seek(0, io.SeekStart); err != nil {
		return false, fmt.Errorf("rewind chunk: %w", err)
	}

	return zstdStreamMatches(ChunkLayoutLegacy, digest, stored)
}

func verifyFramedChunkStream(layout ChunkLayout, digest []byte, stored io.ReadSeeker) (bool, error) {
	header := make([]byte, chunkHeaderLen)
	if _, err := io.ReadFull(stored, header); err != nil {
		return false, ErrChunkNotStreamable
	}

	flags, err := parseChunkHeader(layout, header)
	if err != nil {
		return false, ErrChunkNotStreamable
	}

	switch {
	case flags&chunkFlagSealed != 0:
		return hashStreamMatches(layout, digest, header, stored)
	case flags&chunkFlagZstd != 0:
		return zstdStreamMatches(layout, digest, stored)
	default:
		return hashStreamMatches(layout, digest, nil, stored)
	}
}

func hashStreamMatches(layout ChunkLayout, digest []byte, prefix []byte, r io.Reader) (bool, error) {
	hasher := layout.newHasher()
	_, _ = hasher.Write(prefix)

	if _, err := io.Copy(hasher, r); err != nil {
		return false, fmt.Errorf("read chunk: %w", err)
	}

	return bytes.Equal(hasher.Sum(nil), digest), nil
}

type sourceErrorReader struct {
	r   io.Reader
	err error
}

func (s *sourceErrorReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err = err
	}
	return n, err
}

func zstdStreamMatches(layout ChunkLayout, digest []byte, r io.Reader) (bool, error) {
	decoder := GetZstdDecoder()
	defer PutZstdDecoder(decoder)

	source := &sourceErrorReader{r: r}
	if err := decoder.Reset(source); err != nil {
		if source.err != nil {
			return false, fmt.Errorf("read chunk: %w", source.err)
		}
		return false, nil
	}

	hasher := layout.newHasher()
	if _, err := io.Copy(hasher, decoder); err != nil {
		if source.err != nil {
			return false, fmt.Errorf("read chunk: %w", source.err)
		}
		return false, nil
	}

	return bytes.Equal(hasher.Sum(nil), digest), nil
}
