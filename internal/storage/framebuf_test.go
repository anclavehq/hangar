package storage

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func TestFrameBufferSplitsStreamIntoChunks(t *testing.T) {
	const chunkSize = 4 << 20

	tests := []struct {
		name       string
		size       int
		wantFrames int
		maxPayload int
	}{
		{name: "empty", size: 0, wantFrames: 0, maxPayload: smallFrameBytes},
		{name: "4 KiB object", size: 4 << 10, wantFrames: 1, maxPayload: smallFrameBytes},
		{name: "just under small frame", size: smallFrameBytes - 1, wantFrames: 1, maxPayload: smallFrameBytes},
		{name: "exactly small frame", size: smallFrameBytes, wantFrames: 1, maxPayload: 2 * smallFrameBytes},
		{name: "1 MiB object", size: 1 << 20, wantFrames: 1, maxPayload: 2 << 20},
		{name: "exactly one chunk", size: chunkSize, wantFrames: 1, maxPayload: chunkSize},
		{name: "two and a half chunks", size: chunkSize*2 + chunkSize/2, wantFrames: 3, maxPayload: chunkSize},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := make([]byte, tc.size)
			if _, err := rand.Read(input); err != nil {
				t.Fatalf("rand: %v", err)
			}

			var buf []byte
			frames := newFrameBuffer(&buf, chunkSize)

			var got bytes.Buffer
			count := 0
			src := bytes.NewReader(input)
			for {
				n, err := frames.fill(src, nil)
				if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("fill: %v", err)
				}
				if n == 0 {
					break
				}
				if n > chunkSize {
					t.Fatalf("frame of %d bytes exceeds chunk size %d", n, chunkSize)
				}
				count++
				got.Write(frames.frame()[chunkHeaderLen : chunkHeaderLen+n])
				if err != nil {
					break
				}
			}

			if count != tc.wantFrames {
				t.Fatalf("frames=%d want %d", count, tc.wantFrames)
			}
			if !bytes.Equal(got.Bytes(), input) {
				t.Fatalf("reassembled %d bytes differ from %d input bytes", got.Len(), len(input))
			}
			if got := len(frames.payload()); got > tc.maxPayload {
				t.Fatalf("frame buffer holds %d bytes, want at most %d for a %d byte object", got, tc.maxPayload, tc.size)
			}
		})
	}
}
