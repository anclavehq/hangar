package ioutils

import (
	"context"
	"io"
	"net"
	"sync"
)

const writeToBufferBytes = 256 << 10

var writeToBufferPool = sync.Pool{
	New: func() any {
		b := make([]byte, writeToBufferBytes)
		return &b
	},
}

type CancelableReader struct {
	reader    io.ReadCloser
	ctx       context.Context
	closed    bool
	mu        sync.Mutex
	stopAbort func()
}

func NewCancelableReader(ctx context.Context, reader io.ReadCloser) *CancelableReader {
	return &CancelableReader{
		reader: reader,
		ctx:    ctx,
		closed: false,
	}
}

// NewCancelableResponse wraps a response body written to conn. Once ctx is cancelled it stops
// reading and also fails the write in progress: a client that stopped reading would otherwise
// hold that write, and a server shutdown with it, until the progress timeout.
//
// It watches the Done channel itself instead of using context.AfterFunc: a fasthttp request
// context is recycled after the response, and AfterFunc would read it from another goroutine.
func NewCancelableResponse(ctx context.Context, reader io.ReadCloser, conn net.Conn) *CancelableReader {
	cr := NewCancelableReader(ctx, reader)

	done := ctx.Done()
	if done == nil {
		return cr
	}

	stop := make(chan struct{})
	cr.stopAbort = func() { close(stop) }
	go func() {
		select {
		case <-done:
			AbortWrites(conn)
		case <-stop:
		}
	}()
	return cr
}

func (cr *CancelableReader) Read(p []byte) (n int, err error) {
	select {
	case <-cr.ctx.Done():
		cr.Close()
		return 0, cr.ctx.Err()
	default:
	}

	cr.mu.Lock()
	if cr.closed {
		cr.mu.Unlock()
		return 0, io.EOF
	}
	cr.mu.Unlock()

	return cr.reader.Read(p)
}

func (cr *CancelableReader) Close() error {
	cr.mu.Lock()
	defer cr.mu.Unlock()

	if !cr.closed {
		cr.closed = true
		if cr.stopAbort != nil {
			cr.stopAbort()
		}
		return cr.reader.Close()
	}
	return nil
}

func (cr *CancelableReader) WriteTo(w io.Writer) (int64, error) {
	bp := writeToBufferPool.Get().(*[]byte)
	defer writeToBufferPool.Put(bp)
	buf := *bp

	var written int64
	for {
		n, readErr := cr.Read(buf)
		if n > 0 {
			m, writeErr := w.Write(buf[:n])
			written += int64(m)
			if writeErr != nil {
				return written, writeErr
			}
			if m != n {
				return written, io.ErrShortWrite
			}
		}
		if readErr == io.EOF {
			return written, nil
		}
		if readErr != nil {
			return written, readErr
		}
	}
}
