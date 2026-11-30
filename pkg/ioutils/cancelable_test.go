package ioutils

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

type closingReader struct {
	r        io.Reader
	closed   bool
	closeErr error
}

func (c *closingReader) Read(p []byte) (int, error) {
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	return c.r.Read(p)
}

func (c *closingReader) Close() error {
	c.closed = true
	return c.closeErr
}

func TestCancelableReaderPassthrough(t *testing.T) {
	want := "hello world"
	src := &closingReader{r: strings.NewReader(want)}
	cr := NewCancelableReader(context.Background(), src)

	got, err := io.ReadAll(cr)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != want {
		t.Errorf("got=%q want=%q", string(got), want)
	}
	if err := cr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !src.closed {
		t.Error("underlying reader not closed")
	}
}

func TestCancelableReaderCancelBeforeRead(t *testing.T) {
	src := &closingReader{r: strings.NewReader("never read")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cr := NewCancelableReader(ctx, src)

	buf := make([]byte, 4)
	n, err := cr.Read(buf)
	if n != 0 {
		t.Errorf("n=%d want=0", n)
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err=%v want=context.Canceled", err)
	}
	if !src.closed {
		t.Error("underlying reader not closed after ctx cancel")
	}
}

func TestCancelableReaderCancelMidStream(t *testing.T) {
	body := bytes.Repeat([]byte("A"), 1024)
	src := &closingReader{r: bytes.NewReader(body)}
	ctx, cancel := context.WithCancel(context.Background())
	cr := NewCancelableReader(ctx, src)

	buf := make([]byte, 16)
	if _, err := cr.Read(buf); err != nil {
		t.Fatalf("first Read: %v", err)
	}
	cancel()
	_, err := cr.Read(buf)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err=%v want=context.Canceled", err)
	}
}

func TestCancelableReaderCloseIdempotent(t *testing.T) {
	src := &closingReader{r: strings.NewReader("data")}
	cr := NewCancelableReader(context.Background(), src)

	if err := cr.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := cr.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestCancelableReaderReadAfterCloseReturnsEOF(t *testing.T) {
	src := &closingReader{r: strings.NewReader("data")}
	cr := NewCancelableReader(context.Background(), src)
	if err := cr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	buf := make([]byte, 4)
	n, err := cr.Read(buf)
	if n != 0 {
		t.Errorf("n=%d want=0", n)
	}
	if err != io.EOF {
		t.Errorf("err=%v want=io.EOF", err)
	}
}

type recordingWriter struct {
	bytes.Buffer
	largestWrite int
	onWrite      func()
}

func (w *recordingWriter) Write(p []byte) (int, error) {
	w.largestWrite = max(w.largestWrite, len(p))
	if w.onWrite != nil {
		w.onWrite()
	}
	return w.Buffer.Write(p)
}

func TestCancelableReaderWriteTo(t *testing.T) {
	body := bytes.Repeat([]byte("0123456789abcdef"), (3*writeToBufferBytes)/16+7)

	tests := []struct {
		name        string
		cancelAfter int
		wantErr     error
	}{
		{name: "copies whole stream in large writes"},
		{name: "stops when context is cancelled", cancelAfter: 1, wantErr: context.Canceled},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			src := &closingReader{r: bytes.NewReader(body)}
			cr := NewCancelableReader(ctx, src)

			writes := 0
			w := &recordingWriter{onWrite: func() {
				writes++
				if tc.cancelAfter > 0 && writes == tc.cancelAfter {
					cancel()
				}
			}}

			n, err := cr.WriteTo(w)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want %v", err, tc.wantErr)
			}
			if n != int64(w.Len()) {
				t.Fatalf("reported %d bytes, wrote %d", n, w.Len())
			}

			if tc.wantErr != nil {
				if !src.closed {
					t.Fatal("source not closed after cancellation")
				}
				return
			}

			if !bytes.Equal(w.Bytes(), body) {
				t.Fatalf("copied %d bytes, want %d", w.Len(), len(body))
			}
			if w.largestWrite <= 32<<10 {
				t.Fatalf("largest write %d bytes, want writes larger than 32 KiB", w.largestWrite)
			}
		})
	}
}

func TestCancelledResponseFailsAWriteStalledOnTheClient(t *testing.T) {
	server, _ := acceptPair(t, DefaultConnTimeouts)

	ctx, cancel := context.WithCancel(context.Background())
	cr := NewCancelableResponse(ctx, &closingReader{r: strings.NewReader("body")}, server)

	done := make(chan error, 1)
	go func() {
		_, err := server.Write(make([]byte, 64<<20))
		done <- err
	}()
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("stalled write err = %v, want deadline exceeded", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled response still blocked on the stalled client")
	}
	if err := cr.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
