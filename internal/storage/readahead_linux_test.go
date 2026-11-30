package storage

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestReadAheadReturnsTheFileUnchanged(t *testing.T) {
	want := make([]byte, 3*readAheadWindow+12345)
	if _, err := rand.Read(want); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "chunk")
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		read func(io.Reader) ([]byte, error)
		want []byte
	}{
		{name: "small copies", read: io.ReadAll, want: want},
		{name: "one buffer larger than a window", read: func(r io.Reader) ([]byte, error) {
			buf := make([]byte, len(want))
			_, err := io.ReadFull(r, buf)
			return buf, err
		}, want: want},
		{name: "a range that stops early", read: func(r io.Reader) ([]byte, error) {
			return io.ReadAll(io.LimitReader(r, readAheadWindow/3))
		}, want: want[:readAheadWindow/3]},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			r := readAhead(f)
			defer r.Close()

			got, err := tc.read(r)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !bytes.Equal(got, tc.want) {
				t.Fatalf("read %d bytes that differ from the file's first %d", len(got), len(tc.want))
			}
			if ahead := r.(*aheadReader); ahead.advised > ahead.pos+3*readAheadWindow {
				t.Fatalf("advised up to %d after reading %d bytes", ahead.advised, ahead.pos)
			}
		})
	}
}
