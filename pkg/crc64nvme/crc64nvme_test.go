package crc64nvme

import (
	"bytes"
	"hash/crc64"
	"math/rand/v2"
	"testing"
)

var stdlibTable = crc64.MakeTable(ReflectedPoly)

func TestChecksumMatchesStandardCheckValue(t *testing.T) {
	if got := Checksum([]byte("123456789")); got != 0xae8b14860a799888 {
		t.Fatalf("Checksum(123456789): got=%#x want=0xae8b14860a799888", got)
	}
}

func TestChecksumMatchesStdlibForEveryLength(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	data := make([]byte, 5000)
	for i := range data {
		data[i] = byte(rng.Uint32())
	}

	for n := 0; n <= len(data); n += 7 {
		if got, want := Checksum(data[:n]), crc64.Checksum(data[:n], stdlibTable); got != want {
			t.Fatalf("length %d: got=%#x want=%#x", n, got, want)
		}
	}
}

func TestDigestStreamsAcrossUnalignedWrites(t *testing.T) {
	data := bytes.Repeat([]byte("hangar-crc64-nvme"), 300)
	want := crc64.Checksum(data, stdlibTable)

	tests := []struct {
		name  string
		split int
	}{
		{"single byte writes", 1},
		{"odd writes", 13},
		{"page writes", 4096},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := New()
			for off := 0; off < len(data); off += tt.split {
				end := min(off+tt.split, len(data))
				if _, err := h.Write(data[off:end]); err != nil {
					t.Fatalf("Write: %v", err)
				}
			}

			if got := h.Sum64(); got != want {
				t.Fatalf("Sum64: got=%#x want=%#x", got, want)
			}
		})
	}
}

func benchmarkWrites(b *testing.B, size int, newHash func() hashWriter) {
	buf := make([]byte, size)
	b.SetBytes(int64(size))
	b.ReportAllocs()

	for i := 0; i < b.N; i++ {
		h := newHash()
		_, _ = h.Write(buf)
		_ = h.Sum64()
	}
}

type hashWriter interface {
	Write([]byte) (int, error)
	Sum64() uint64
}

func BenchmarkCRC64NVME(b *testing.B) {
	sizes := []struct {
		name string
		size int
	}{
		{"1KiB", 1 << 10},
		{"32KiB", 32 << 10},
		{"1MiB", 1 << 20},
	}

	for _, s := range sizes {
		b.Run("stdlib-"+s.name, func(b *testing.B) {
			benchmarkWrites(b, s.size, func() hashWriter { return crc64.New(stdlibTable) })
		})
		b.Run("slicing8-"+s.name, func(b *testing.B) {
			benchmarkWrites(b, s.size, func() hashWriter { return New() })
		})
	}
}
