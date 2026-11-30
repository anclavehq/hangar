package storage

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// readAheadWindow was measured on a 200 IOPS, 100 MB/s drive with 16 concurrent readers: 512 KiB
// windows read 4 MiB files at 85 MiB/s, against 47 MiB/s with 1 MiB windows, 28 MiB/s when
// advising the whole file and 23 MiB/s with the kernel's own 128 KiB readahead.
const readAheadWindow = 512 << 10

// readAhead wraps a chunk file read from its start. Each read is capped to one window and the
// advice stays one window past it, so the kernel reads in large requests with the next one in
// flight, instead of 128 KiB requests that cap cold reads on a drive limited in IOPS. A reader
// that stops early, at the end of a range, wastes at most two windows.
func readAhead(f *os.File) io.ReadCloser {
	return &aheadReader{f: f}
}

type aheadReader struct {
	f       *os.File
	pos     int64
	advised int64
}

func (r *aheadReader) Read(p []byte) (int, error) {
	p = p[:min(len(p), readAheadWindow)]
	if need := r.pos + int64(len(p)) + readAheadWindow; need > r.advised {
		start := max(r.advised, r.pos)
		end := need + readAheadWindow
		_ = unix.Fadvise(int(r.f.Fd()), start, end-start, unix.FADV_WILLNEED) // advice only: a refusal changes nothing but speed
		r.advised = end
	}
	n, err := r.f.Read(p)
	r.pos += int64(n)
	return n, err
}

func (r *aheadReader) Close() error {
	return r.f.Close()
}
