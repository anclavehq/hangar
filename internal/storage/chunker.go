package storage

import (
	"bytes"
	"crypto/cipher"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/klauspost/compress/zstd"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/pkg/crypto"
)

type EncryptParams struct {
	Key         []byte
	NoncePrefix []byte
	PartNumber  uint16
}

func ChunkNonceIdx(part uint16, local uint64) uint64 {
	return (uint64(part) << 40) | local
}

var zstdEncoder = newZstdEncoder()

func newZstdEncoder() *zstd.Encoder {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithLowerEncoderMem(true))
	if err != nil {
		panic(fmt.Errorf("zstd encoder init: %w", err))
	}
	return enc
}

var chunkBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, 0)
		return &b
	},
}

func getChunkBuf(size int) *[]byte {
	bp := chunkBufPool.Get().(*[]byte)
	if cap(*bp) < size {
		*bp = make([]byte, size)
	} else {
		*bp = (*bp)[:size]
	}
	return bp
}

func putChunkBuf(bp *[]byte) {
	*bp = (*bp)[:0]
	chunkBufPool.Put(bp)
}

const smallFrameBytes = 64 << 10

type frameBuffer struct {
	buf       *[]byte
	chunkSize int
}

func newFrameBuffer(buf *[]byte, chunkSize int) *frameBuffer {
	initial := chunkHeaderLen + min(smallFrameBytes, chunkSize)
	if cap(*buf) < initial {
		*buf = make([]byte, initial)
	}

	*buf = (*buf)[:min(cap(*buf), chunkHeaderLen+chunkSize)]
	return &frameBuffer{buf: buf, chunkSize: chunkSize}
}

func (f *frameBuffer) frame() []byte {
	return *f.buf
}

func (f *frameBuffer) payload() []byte {
	return (*f.buf)[chunkHeaderLen:]
}

func (f *frameBuffer) fill(r io.Reader, observe func([]byte)) (int, error) {
	filled := 0
	for {
		window := f.payload()[filled:]
		n, err := io.ReadAtLeast(r, window, fillStep(len(window), observe))
		if observe != nil {
			observe(window[:n])
		}

		filled += n
		if err != nil || filled == f.chunkSize {
			return filled, err
		}
		if filled == len(f.payload()) {
			f.grow(filled)
		}
	}
}

func fillStep(window int, observe func([]byte)) int {
	if observe == nil {
		return window
	}
	return min(window, digestSegmentBytes)
}

func (f *frameBuffer) grow(filled int) {
	next := make([]byte, chunkHeaderLen+min(2*len(f.payload()), f.chunkSize))
	copy(next[chunkHeaderLen:], f.payload()[:filled])
	*f.buf = next
}

var zstdDecoderPool = sync.Pool{
	New: func() any {
		dec, err := zstd.NewReader(nil)
		if err != nil {
			panic(fmt.Errorf("zstd decoder init: %w", err))
		}
		return dec
	},
}

func GetZstdDecoder() *zstd.Decoder {
	return zstdDecoderPool.Get().(*zstd.Decoder)
}

func PutZstdDecoder(dec *zstd.Decoder) {
	_ = dec.Reset(nil)
	zstdDecoderPool.Put(dec)
}

func ChunkAndHash(r io.Reader, chunkDir string) ([]string, string, int64, error) {
	return ChunkAndHashOpts(r, chunkDir, nil)
}

type chunkEncoder struct {
	enc      *EncryptParams
	aead     cipher.AEAD
	compress bool
	outBuf   *[]byte
	sealBuf  *[]byte
}

func newChunkEncoder(enc *EncryptParams) (*chunkEncoder, error) {
	aead, err := newChunkAEAD(enc)
	if err != nil {
		return nil, err
	}

	e := &chunkEncoder{
		enc:      enc,
		aead:     aead,
		compress: config.CompressionEnabled(),
		outBuf:   getChunkBuf(chunkHeaderLen),
	}
	if enc != nil {
		e.sealBuf = getChunkBuf(0)
	}
	return e, nil
}

func newBufferedChunkEncoder(enc *EncryptParams, aead cipher.AEAD, buffers *ingestBuffers) *chunkEncoder {
	return &chunkEncoder{
		enc:      enc,
		aead:     aead,
		compress: config.CompressionEnabled(),
		outBuf:   &buffers.out,
		sealBuf:  &buffers.seal,
	}
}

func newChunkAEAD(enc *EncryptParams) (cipher.AEAD, error) {
	if enc == nil {
		return nil, nil
	}

	aead, err := crypto.NewAEAD(enc.Key)
	if err != nil {
		return nil, fmt.Errorf("init chunk cipher: %w", err)
	}
	return aead, nil
}

func (e *chunkEncoder) release() {
	putChunkBuf(e.outBuf)
	if e.sealBuf != nil {
		putChunkBuf(e.sealBuf)
	}
}

func (w *chunkEncoder) encode(frame []byte, localIdx uint64) (string, []byte, error) {
	payload, err := w.encodeFrame(frame, localIdx)
	if err != nil {
		return "", nil, err
	}

	if w.enc != nil {
		return chunkID(currentChunkLayout, currentChunkLayout.digest(payload)), payload, nil
	}
	return chunkID(currentChunkLayout, currentChunkLayout.digest(frame[chunkHeaderLen:])), payload, nil
}

func (w *chunkEncoder) encodeFrame(frame []byte, localIdx uint64) ([]byte, error) {
	plain := frame[chunkHeaderLen:]

	if w.enc != nil {
		return w.seal(plain, localIdx)
	}

	if compressed, ok := w.compressInto((*w.outBuf)[:chunkHeaderLen], plain); ok {
		header := chunkHeader(currentChunkLayout, chunkFlagZstd)
		copy(compressed, header[:])
		return compressed, nil
	}

	header := chunkHeader(currentChunkLayout, 0)
	copy(frame, header[:])
	return frame, nil
}

func (w *chunkEncoder) seal(plain []byte, localIdx uint64) ([]byte, error) {
	body := plain
	flags := chunkFlagSealed

	if compressed, ok := w.compressInto((*w.outBuf)[:0], plain); ok {
		body = compressed
		flags |= chunkFlagZstd
	}

	nonce, err := crypto.ChunkNonce(w.enc.NoncePrefix, ChunkNonceIdx(w.enc.PartNumber, localIdx))
	if err != nil {
		return nil, fmt.Errorf("chunk nonce: %w", err)
	}

	header := chunkHeader(currentChunkLayout, flags)
	sealed := append((*w.sealBuf)[:0], header[:]...)
	sealed = w.aead.Seal(sealed, nonce, body, header[:])
	*w.sealBuf = sealed

	return sealed, nil
}

func (w *chunkEncoder) compressInto(dst, plain []byte) ([]byte, bool) {
	if !w.compress {
		return nil, false
	}

	if len(plain) > compressionSampleBytes {
		sample := plain[:compressionSampleBytes]
		dst = w.encodeZstd(dst, sample)
		if !compressionSaves(len(sample), len(*w.outBuf)-len(dst), minSampleSavingDivisor) {
			return nil, false
		}
	}

	dst = w.encodeZstd(dst, plain)
	out := *w.outBuf

	return out, compressionSaves(len(plain), len(out)-len(dst), minCompressionSavingDivisor)
}

func (w *chunkEncoder) encodeZstd(dst, plain []byte) []byte {
	dst = slices.Grow(dst, zstdEncoder.MaxEncodedSize(len(plain)))
	*w.outBuf = zstdEncoder.EncodeAll(plain, dst)
	return dst
}

type memReadCloser struct {
	buf []byte
	off int
}

func (m *memReadCloser) Read(p []byte) (int, error) {
	if m.off >= len(m.buf) {
		return 0, io.EOF
	}
	n := copy(p, m.buf[m.off:])
	m.off += n
	return n, nil
}

func (m *memReadCloser) Close() error { return nil }

func OpenChunk(id string) (io.ReadCloser, error) {
	layout, digest, err := ParseChunkID(id)
	if err != nil {
		return nil, err
	}

	rc, err := ActiveChunkStore().OpenRaw(id)
	if err != nil {
		return nil, fmt.Errorf("failed to open chunk %s: %w", id, err)
	}

	if layout == ChunkLayoutLegacy {
		return openLegacyPlainChunk(id, digest, rc)
	}
	return openFramedPlainChunk(id, layout, rc)
}

func openFramedPlainChunk(id string, layout ChunkLayout, rc io.ReadCloser) (io.ReadCloser, error) {
	var header [chunkHeaderLen]byte
	if _, err := io.ReadFull(rc, header[:]); err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("read chunk %s header: %w", id, err)
	}

	flags, err := parseChunkHeader(layout, header[:])
	if err != nil {
		_ = rc.Close()
		return nil, fmt.Errorf("chunk %s: %w", id, err)
	}
	if flags&chunkFlagSealed != 0 {
		_ = rc.Close()
		return nil, fmt.Errorf("chunk %s: %w: sealed chunk read without key", id, ErrInvalidChunkHeader)
	}

	if flags&chunkFlagZstd == 0 {
		return rc, nil
	}

	decoder := GetZstdDecoder()
	if err := decoder.Reset(rc); err != nil {
		PutZstdDecoder(decoder)
		_ = rc.Close()
		return nil, fmt.Errorf("failed to reset zstd decoder for %s: %w", id, err)
	}

	return &chunkReader{decoder: decoder, file: rc}, nil
}

func openLegacyPlainChunk(id string, digest []byte, rc io.ReadCloser) (io.ReadCloser, error) {
	prefix := make([]byte, len(zstdFrameMagic))
	n, err := io.ReadFull(rc, prefix)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		_ = rc.Close()
		return nil, fmt.Errorf("read chunk %s: %w", id, err)
	}
	prefix = prefix[:n]

	if !hasZstdMagic(prefix) {
		return &prefixedReadCloser{Reader: io.MultiReader(bytes.NewReader(prefix), rc), closer: rc}, nil
	}

	rest, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		return nil, fmt.Errorf("read chunk %s: %w", id, err)
	}

	plain, err := decodeLegacyPlainChunk(digest, append(prefix, rest...))
	if err != nil {
		return nil, fmt.Errorf("decode chunk %s: %w", id, err)
	}
	return &memReadCloser{buf: plain}, nil
}

func OpenSealedChunk(id string, aead cipher.AEAD, nonce []byte, expectedLen int64) (io.ReadCloser, error) {
	layout, _, err := ParseChunkID(id)
	if err != nil {
		return nil, err
	}

	rc, err := ActiveChunkStore().OpenRaw(id)
	if err != nil {
		return nil, fmt.Errorf("failed to open chunk %s: %w", id, err)
	}
	stored, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		return nil, fmt.Errorf("read chunk %s: %w", id, err)
	}

	var plain []byte
	if layout != ChunkLayoutLegacy {
		plain, err = openFramedSealedChunk(layout, stored, aead, nonce)
	} else {
		plain, err = openLegacySealedChunk(stored, aead, nonce, expectedLen)
	}
	if err != nil {
		return nil, fmt.Errorf("open sealed chunk %s: %w", id, err)
	}

	return &memReadCloser{buf: plain}, nil
}

func openLegacySealedChunk(stored []byte, aead cipher.AEAD, nonce []byte, expectedLen int64) ([]byte, error) {
	opened, err := aead.Open(nil, nonce, stored, nil)
	if err != nil {
		return nil, crypto.ErrAuthFailed
	}
	return legacySealedPlaintext(opened, expectedLen, config.CompressionEnabled())
}

type prefixedReadCloser struct {
	io.Reader
	closer io.Closer
}

func (p *prefixedReadCloser) Close() error { return p.closer.Close() }

type chunkReader struct {
	decoder *zstd.Decoder
	file    io.ReadCloser
}

func (cr *chunkReader) Read(p []byte) (int, error) {
	return cr.decoder.Read(p)
}

func (cr *chunkReader) Close() error {
	PutZstdDecoder(cr.decoder)
	return cr.file.Close()
}
