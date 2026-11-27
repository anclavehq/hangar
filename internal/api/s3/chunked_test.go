package s3

import (
	"bytes"
	"errors"
	"io"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestChunkedRejectsOversizeChunk(t *testing.T) {
	ah := &AuthHeader{UnsignedChunks: true}
	cr := newChunkedReader(strings.NewReader("7fffffffffffffff\r\n"), ah, 1<<62)

	_, err := cr.Read(make([]byte, 16))
	if !errors.Is(err, ErrChunkedMalformed) {
		t.Fatalf("want ErrChunkedMalformed for oversize chunk, got %v", err)
	}
}

func TestChunkedReadsUnsignedChunk(t *testing.T) {
	ah := &AuthHeader{UnsignedChunks: true}
	payload := "hello"
	frame := "5\r\n" + payload + "\r\n0\r\n\r\n"
	cr := newChunkedReader(strings.NewReader(frame), ah, int64(len(payload)))

	buf := make([]byte, len(payload))
	n, err := cr.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(buf[:n]) != payload {
		t.Fatalf("got %q want %q", buf[:n], payload)
	}
}

const (
	testChunkAmzDate = "20260101T000000Z"
	testChunkScope   = "20260101/us-east-1/s3/aws4_request"
	testChunkSeedSig = "0000000000000000000000000000000000000000000000000000000000000000"
)

func testChunkAuthHeader(verify bool) *AuthHeader {
	return &AuthHeader{
		Signature:      testChunkSeedSig,
		SigningKey:     DeriveSigningKey("secret", "20260101", "us-east-1", "s3"),
		AmzDate:        testChunkAmzDate,
		Date:           "20260101",
		Region:         "us-east-1",
		Service:        "s3",
		UnsignedChunks: !verify,
	}
}

func signTestChunk(ah *AuthHeader, prevSig string, data []byte) string {
	sts := "AWS4-HMAC-SHA256-PAYLOAD\n" +
		testChunkAmzDate + "\n" +
		testChunkScope + "\n" +
		prevSig + "\n" +
		emptyStringSHA256 + "\n" +
		sha256Hex(string(data))
	return Sign(sts, ah.SigningKey)
}

func buildSignedChunkedBody(ah *AuthHeader, payload []byte, chunkSize int) []byte {
	var b strings.Builder
	prev := ah.Signature

	for off := 0; ; off += chunkSize {
		off = min(off, len(payload))
		end := min(off+chunkSize, len(payload))
		data := payload[off:end]
		sig := signTestChunk(ah, prev, data)
		prev = sig

		b.WriteString(strconv.FormatInt(int64(len(data)), 16))
		b.WriteString(";chunk-signature=")
		b.WriteString(sig)
		b.WriteString("\r\n")
		b.Write(data)
		b.WriteString("\r\n")

		if len(data) == 0 {
			return []byte(b.String())
		}
	}
}

func TestChunkedSignedRoundTrip(t *testing.T) {
	ah := testChunkAuthHeader(true)

	tests := []struct {
		name      string
		size      int
		chunkSize int
		readSize  int
	}{
		{name: "single chunk", size: 100, chunkSize: 1024, readSize: 4096},
		{name: "many chunks small reads", size: 10000, chunkSize: 1000, readSize: 7},
		{name: "exact multiple", size: 4096, chunkSize: 1024, readSize: 1024},
		{name: "empty body", size: 0, chunkSize: 1024, readSize: 64},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload := bytes.Repeat([]byte("abcdefghij"), tt.size/10+1)[:tt.size]
			body := buildSignedChunkedBody(ah, payload, tt.chunkSize)
			cr := newChunkedReader(bytes.NewReader(body), ah, int64(len(payload)))

			var got bytes.Buffer
			buf := make([]byte, tt.readSize)
			for {
				n, err := cr.Read(buf)
				got.Write(buf[:n])
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("read: %v", err)
				}
			}

			if !bytes.Equal(got.Bytes(), payload) {
				t.Fatalf("decoded %d bytes, want %d", got.Len(), len(payload))
			}
		})
	}
}

func TestChunkedRejectsTamperedChunk(t *testing.T) {
	ah := testChunkAuthHeader(true)
	payload := bytes.Repeat([]byte("x"), 3000)
	body := buildSignedChunkedBody(ah, payload, 1000)
	body[bytes.Index(body, []byte("xxx"))+1500] = 'y'

	cr := newChunkedReader(bytes.NewReader(body), ah, int64(len(payload)))
	_, err := io.Copy(io.Discard, cr)
	if !errors.Is(err, ErrChunkedBadSignature) {
		t.Fatalf("want ErrChunkedBadSignature, got %v", err)
	}
}

func TestChunkedFramingLimits(t *testing.T) {
	longExt := strings.Repeat("a", 5000)
	manyTrailers := strings.Repeat("x-amz-meta-t: v\r\n", 40)

	tests := []struct {
		name    string
		frame   string
		trailer bool
	}{
		{name: "header line over 4 KiB", frame: "5;" + longExt + "\r\nhello\r\n0\r\n\r\n"},
		{name: "header line without newline", frame: "5" + longExt},
		{name: "trailer line over 4 KiB", frame: "5\r\nhello\r\n0\r\nx-amz-checksum-crc32:" + longExt + "\r\n\r\n", trailer: true},
		{name: "more than 32 trailers", frame: "5\r\nhello\r\n0\r\n" + manyTrailers + "\r\n", trailer: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ah := &AuthHeader{UnsignedChunks: true, Trailer: tt.trailer}
			cr := newChunkedReader(strings.NewReader(tt.frame), ah, 5)

			_, err := io.Copy(io.Discard, cr)
			if !errors.Is(err, ErrChunkedMalformed) {
				t.Fatalf("want ErrChunkedMalformed, got %v", err)
			}
		})
	}
}

func TestChunkedAnnouncedSizeDoesNotPreallocate(t *testing.T) {
	ah := &AuthHeader{UnsignedChunks: true}
	frame := "3ffffff\r\nhello"

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	cr := newChunkedReader(strings.NewReader(frame), ah, maxAWSChunkSize)
	_, err := io.Copy(io.Discard, cr)

	runtime.ReadMemStats(&after)

	if !errors.Is(err, ErrChunkedMalformed) {
		t.Fatalf("want ErrChunkedMalformed for truncated chunk, got %v", err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Fatalf("decoder allocated %d bytes for a 5-byte body", allocated)
	}
}

func BenchmarkChunkedSignedDecode(b *testing.B) {
	ah := testChunkAuthHeader(true)
	payload := bytes.Repeat([]byte("0123456789abcdef"), (1<<20)/16)
	body := buildSignedChunkedBody(ah, payload, 64<<10)
	buf := make([]byte, 32<<10)

	b.SetBytes(int64(len(payload)))
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		cr := newChunkedReader(bytes.NewReader(body), ah, int64(len(payload)))
		if _, err := io.CopyBuffer(io.Discard, struct{ io.Reader }{cr}, buf); err != nil {
			b.Fatalf("decode: %v", err)
		}
	}
}
