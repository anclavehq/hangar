package s3

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
)

var (
	ErrChunkedMalformed    = errors.New("aws-chunked: malformed framing")
	ErrChunkedBadSignature = errors.New("aws-chunked: chunk signature mismatch")
	ErrIncompleteBody      = errors.New("aws-chunked: decoded body shorter than x-amz-decoded-content-length")
	ErrBodyExceedsDeclared = errors.New("aws-chunked: decoded body longer than x-amz-decoded-content-length")
)

const (
	maxAWSChunkSize      = 64 << 20
	maxChunkedLineBytes  = 4 << 10
	maxChunkedTrailers   = 32
	chunkSignatureLength = 64
)

var chunkedSourcePool = sync.Pool{
	New: func() any {
		return bufio.NewReaderSize(nil, maxChunkedLineBytes)
	},
}

type chunkedReader struct {
	src            *bufio.Reader
	prevSig        string
	signingKey     []byte
	amzDate        string
	scope          string
	chunkHash      hash.Hash
	chunkSig       []byte
	remaining      int64
	inChunk        bool
	err            error
	verify         bool
	trailer        bool
	declaredLength int64
	decodedLength  int64
	trailers       map[string]string
}

func newChunkedReader(src io.Reader, ah *AuthHeader, declaredLength int64) *chunkedReader {
	scope := ah.Date + "/" + ah.Region + "/" + ah.Service + "/" + scopeTerminator

	br := chunkedSourcePool.Get().(*bufio.Reader)
	br.Reset(src)

	cr := &chunkedReader{
		src:            br,
		prevSig:        ah.Signature,
		signingKey:     ah.SigningKey,
		amzDate:        ah.AmzDate,
		scope:          scope,
		verify:         !ah.UnsignedChunks,
		trailer:        ah.Trailer,
		declaredLength: declaredLength,
		trailers:       map[string]string{},
	}

	if cr.verify {
		cr.chunkHash = sha256.New()
		cr.chunkSig = make([]byte, 0, chunkSignatureLength)
	}

	return cr
}

func (cr *chunkedReader) trailerValue(name string) (string, bool) {
	v, ok := cr.trailers[name]
	return v, ok
}

func (cr *chunkedReader) Read(p []byte) (int, error) {
	if cr.err != nil {
		return 0, cr.err
	}

	if !cr.inChunk {
		if err := cr.readChunkHeader(); err != nil {
			return 0, cr.fail(err)
		}

		if !cr.inChunk {
			return 0, cr.fail(io.EOF)
		}
	}

	if len(p) == 0 {
		return 0, nil
	}

	if int64(len(p)) > cr.remaining {
		p = p[:cr.remaining]
	}

	n, err := cr.src.Read(p)
	if n > 0 {
		cr.remaining -= int64(n)
		if cr.verify {
			cr.chunkHash.Write(p[:n])
		}
	}

	if cr.remaining == 0 {
		if endErr := cr.finishChunk(); endErr != nil {
			return n, cr.fail(endErr)
		}
		return n, nil
	}

	if err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return n, cr.fail(fmt.Errorf("%w: read chunk body: %v", ErrChunkedMalformed, err))
	}

	return n, nil
}

func (cr *chunkedReader) fail(err error) error {
	cr.err = err
	if cr.src != nil {
		cr.src.Reset(nil)
		chunkedSourcePool.Put(cr.src)
		cr.src = nil
	}
	return err
}

func (cr *chunkedReader) readLine(what string) ([]byte, error) {
	line, err := cr.src.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, fmt.Errorf("%w: %s line exceeds %d bytes", ErrChunkedMalformed, what, maxChunkedLineBytes)
	}

	return bytes.TrimRight(line, "\r\n"), err
}

func (cr *chunkedReader) readChunkHeader() error {
	line, err := cr.readLine("chunk header")
	if err != nil {
		if errors.Is(err, ErrChunkedMalformed) {
			return err
		}
		return fmt.Errorf("%w: read header: %v", ErrChunkedMalformed, err)
	}

	if len(line) == 0 {
		return fmt.Errorf("%w: empty header", ErrChunkedMalformed)
	}

	sizePart, sigPart := splitChunkHeader(line)

	size, err := strconv.ParseInt(string(sizePart), 16, 64)
	if err != nil || size < 0 {
		return fmt.Errorf("%w: bad chunk size %q", ErrChunkedMalformed, sizePart)
	}
	if size > maxAWSChunkSize {
		return fmt.Errorf("%w: chunk size %d exceeds %d", ErrChunkedMalformed, size, maxAWSChunkSize)
	}

	if cr.verify {
		chunkSig := parseChunkSig(sigPart)
		if len(chunkSig) == 0 {
			return fmt.Errorf("%w: missing chunk signature", ErrChunkedMalformed)
		}
		cr.chunkSig = append(cr.chunkSig[:0], chunkSig...)
		cr.chunkHash.Reset()
	}

	if size == 0 {
		return cr.finishBody()
	}

	if cr.decodedLength+size > cr.declaredLength {
		return fmt.Errorf("%w: more than %d bytes", ErrBodyExceedsDeclared, cr.declaredLength)
	}

	cr.decodedLength += size
	cr.remaining = size
	cr.inChunk = true
	return nil
}

func (cr *chunkedReader) finishChunk() error {
	cr.inChunk = false

	if err := cr.verifyCurrentChunk(); err != nil {
		return err
	}

	return cr.readCRLF()
}

func (cr *chunkedReader) finishBody() error {
	if err := cr.verifyCurrentChunk(); err != nil {
		return err
	}

	if cr.decodedLength < cr.declaredLength {
		return fmt.Errorf("%w: got %d of %d bytes", ErrIncompleteBody, cr.decodedLength, cr.declaredLength)
	}

	if cr.trailer {
		return cr.readTrailerSection()
	}

	return cr.readCRLF()
}

func (cr *chunkedReader) verifyCurrentChunk() error {
	if !cr.verify {
		return nil
	}

	var sum [sha256.Size]byte
	if err := cr.verifyChunkSig(cr.chunkHash.Sum(sum[:0]), cr.chunkSig); err != nil {
		return err
	}

	cr.prevSig = string(cr.chunkSig)
	return nil
}

func (cr *chunkedReader) readCRLF() error {
	cr1, err := cr.src.ReadByte()
	if err != nil {
		return fmt.Errorf("%w: read chunk crlf: %v", ErrChunkedMalformed, err)
	}

	lf, err := cr.src.ReadByte()
	if err != nil {
		return fmt.Errorf("%w: read chunk crlf: %v", ErrChunkedMalformed, err)
	}

	if cr1 != '\r' || lf != '\n' {
		return fmt.Errorf("%w: missing crlf after chunk", ErrChunkedMalformed)
	}
	return nil
}

func (cr *chunkedReader) readTrailerSection() error {
	var trailerSig string
	var headers []string

	for lines := 0; ; lines++ {
		line, err := cr.readLine("trailer")
		if errors.Is(err, ErrChunkedMalformed) {
			return err
		}

		if err != nil {
			if errors.Is(err, io.EOF) && len(line) == 0 {
				break
			}
			return fmt.Errorf("%w: read trailer: %v", ErrChunkedMalformed, err)
		}

		if len(line) == 0 {
			break
		}

		if lines == maxChunkedTrailers {
			return fmt.Errorf("%w: more than %d trailer lines", ErrChunkedMalformed, maxChunkedTrailers)
		}

		trimmed := string(line)
		if rest, ok := strings.CutPrefix(trimmed, "x-amz-trailer-signature:"); ok {
			trailerSig = strings.TrimSpace(rest)
			continue
		}

		headers = append(headers, trimmed)
	}

	if cr.verify {
		if trailerSig == "" {
			return fmt.Errorf("%w: missing trailer signature", ErrChunkedMalformed)
		}
		if err := cr.verifyTrailerSig(headers, trailerSig); err != nil {
			return err
		}
	}

	for _, h := range headers {
		name, value, found := strings.Cut(h, ":")
		if !found {
			return fmt.Errorf("%w: bad trailer header %q", ErrChunkedMalformed, h)
		}
		cr.trailers[strings.ToLower(strings.TrimSpace(name))] = strings.TrimSpace(value)
	}

	return nil
}

func (cr *chunkedReader) verifyTrailerSig(headers []string, trailerSig string) error {
	canonical := make([]string, 0, len(headers))
	for _, h := range headers {
		name, value, found := strings.Cut(h, ":")
		if !found {
			return fmt.Errorf("%w: bad trailer header %q", ErrChunkedMalformed, h)
		}
		canonical = append(canonical, strings.ToLower(strings.TrimSpace(name))+":"+strings.TrimSpace(value))
	}
	sort.Strings(canonical)

	trailerHash := sha256.Sum256([]byte(strings.Join(canonical, "\n") + "\n"))

	sts := "AWS4-HMAC-SHA256-TRAILER\n" +
		cr.amzDate + "\n" +
		cr.scope + "\n" +
		cr.prevSig + "\n" +
		hex.EncodeToString(trailerHash[:])

	expected := Sign(sts, cr.signingKey)
	if subtle.ConstantTimeCompare([]byte(expected), []byte(trailerSig)) != 1 {
		return ErrChunkedBadSignature
	}

	return nil
}

func splitChunkHeader(line []byte) (sizePart, sigPart []byte) {
	semi := bytes.IndexByte(line, ';')
	if semi < 0 {
		return line, nil
	}
	return line[:semi], line[semi+1:]
}

func parseChunkSig(sigPart []byte) []byte {
	rest, ok := bytes.CutPrefix(sigPart, []byte("chunk-signature="))
	if !ok {
		return nil
	}
	return rest
}

func (cr *chunkedReader) verifyChunkSig(dataHash, chunkSig []byte) error {
	sts := "AWS4-HMAC-SHA256-PAYLOAD\n" +
		cr.amzDate + "\n" +
		cr.scope + "\n" +
		cr.prevSig + "\n" +
		emptyStringSHA256 + "\n" +
		hex.EncodeToString(dataHash)

	expected := Sign(sts, cr.signingKey)
	if subtle.ConstantTimeCompare([]byte(expected), chunkSig) != 1 {
		return ErrChunkedBadSignature
	}

	return nil
}
