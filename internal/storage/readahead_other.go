//go:build !linux

package storage

import (
	"io"
	"os"
)

func readAhead(f *os.File) io.ReadCloser {
	return f
}
