package object

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc64"
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

var crc64NVMETable = crc64.MakeTable(crc64NVMEReflectedPoly)

func crc64NVMEBase64(data []byte) string {
	out := make([]byte, crc64.Size)
	binary.BigEndian.PutUint64(out, crc64.Checksum(data, crc64NVMETable))
	return base64.StdEncoding.EncodeToString(out)
}

func TestCRC64NVMECheckValue(t *testing.T) {
	if got := crc64.Checksum([]byte("123456789"), crc64NVMETable); got != 0xae8b14860a799888 {
		t.Fatalf("crc64nvme(123456789)=%#x want 0xae8b14860a799888", got)
	}
}

func TestCRC64Combine(t *testing.T) {
	tests := []struct {
		name  string
		left  []byte
		right []byte
	}{
		{name: "check string split", left: []byte("1234"), right: []byte("56789")},
		{name: "empty right", left: []byte("hangar"), right: nil},
		{name: "empty left", left: nil, right: []byte("hangar")},
		{name: "single byte right", left: bytes.Repeat([]byte("a"), 1000), right: []byte("b")},
		{name: "large right", left: []byte("head"), right: bytes.Repeat([]byte{0xff, 0x00, 0x5a}, 70000)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := crc64.Checksum(append(append([]byte{}, tt.left...), tt.right...), crc64NVMETable)
			got := crc64Combine(crc64.Checksum(tt.left, crc64NVMETable), crc64.Checksum(tt.right, crc64NVMETable), int64(len(tt.right)), crc64NVMEReflectedPoly)
			if got != want {
				t.Fatalf("combine=%#x want %#x", got, want)
			}
		})
	}
}

func TestMultipartCRC64NVMEIsFullObject(t *testing.T) {
	tests := []struct {
		name  string
		parts [][]byte
	}{
		{name: "single part", parts: [][]byte{[]byte("123456789")}},
		{name: "uneven parts", parts: [][]byte{bytes.Repeat([]byte("A"), 2048), bytes.Repeat([]byte("B"), 1500), []byte("C")}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "crcmp")

			init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: "crcmp", Key: "k", ChecksumAlgorithm: checksumAlgoCRC64NVME})
			if err != nil {
				t.Fatalf("InitiateMultipart: %v", err)
			}

			var whole []byte
			partNumbers := make([]int, 0, len(tt.parts))
			for i, p := range tt.parts {
				whole = append(whole, p...)
				partNumbers = append(partNumbers, i+1)
				if _, err := UploadPart(&UploadPartRequest{Bucket: "crcmp", Key: "k", UploadID: init.UploadID, PartNumber: i + 1, Body: bytes.NewReader(p), ChecksumAlgorithm: checksumAlgoCRC64NVME, ChecksumValue: crc64NVMEBase64(p)}); err != nil {
					t.Fatalf("UploadPart %d: %v", i+1, err)
				}
			}

			if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "crcmp", Key: "k", UploadID: init.UploadID, Parts: partNumbers}); err != nil {
				t.Fatalf("CompleteMultipart: %v", err)
			}

			m, err := GetMetadata("crcmp", "k")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if want := crc64NVMEBase64(whole); m.ChecksumAlgorithm != checksumAlgoCRC64NVME || m.ChecksumValue != want {
				t.Fatalf("checksum algo=%q value=%q want %q", m.ChecksumAlgorithm, m.ChecksumValue, want)
			}
		})
	}
}
