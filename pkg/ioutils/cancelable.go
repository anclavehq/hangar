package ioutils

import (
	"context"
	"io"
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
	reader io.ReadCloser
	ctx    context.Context
	closed bool
	mu     sync.Mutex
}

func NewCancelableReader(ctx context.Context, reader io.ReadCloser) *CancelableReader {
	return &CancelableReader{
		reader: reader,
		ctx:    ctx,
		closed: false,
	}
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
