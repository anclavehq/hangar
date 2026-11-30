package ec

import (
	"bytes"
	"crypto/rand"
	"errors"
	"testing"
)

func frameShard(t *testing.T, h ShardHeader, body []byte) []byte {
	t.Helper()

	header, err := h.Frame(body)
	if err != nil {
		t.Fatalf("Frame: %v", err)
	}
	return append(header[:], body...)
}

func TestShardFrameRoundtrip(t *testing.T) {
	cases := []struct {
		name   string
		header ShardHeader
		size   int
	}{
		{"erasure", ShardHeader{Kind: KindErasure, Data: 3, Parity: 1, Index: 2, PayloadLen: 3000}, 1000},
		{"replica", ShardHeader{Kind: KindReplica, Data: 6, Parity: 2, Index: 1, PayloadLen: 4096}, 4096},
		{"empty body", ShardHeader{Kind: KindErasure, Data: 2, Parity: 2, Index: 3}, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := make([]byte, tc.size)
			_, _ = rand.Read(body)

			got, gotBody, err := ParseShard(frameShard(t, tc.header, body))
			if err != nil {
				t.Fatalf("ParseShard: %v", err)
			}
			if got != tc.header {
				t.Fatalf("header = %+v, want %+v", got, tc.header)
			}
			if !bytes.Equal(gotBody, body) {
				t.Fatal("body changed through the frame")
			}
		})
	}
}

func TestShardFrameDetectsEveryFlippedByte(t *testing.T) {
	body := make([]byte, 64)
	_, _ = rand.Read(body)
	raw := frameShard(t, ShardHeader{Kind: KindErasure, Data: 4, Parity: 2, Index: 5, PayloadLen: 250}, body)

	for i := range raw {
		corrupt := bytes.Clone(raw)
		corrupt[i] ^= 0x01

		if _, _, err := ParseShard(corrupt); !errors.Is(err, ErrCorruptShard) {
			t.Fatalf("flipping byte %d: err = %v, want ErrCorruptShard", i, err)
		}
	}
}

func TestShardFrameRejectsTruncatedAndInvalid(t *testing.T) {
	raw := frameShard(t, ShardHeader{Kind: KindErasure, Data: 2, Parity: 1, Index: 0, PayloadLen: 10}, []byte("hello"))

	cases := []struct {
		name string
		raw  []byte
	}{
		{"empty", nil},
		{"short header", raw[:HeaderLen-1]},
		{"truncated body", raw[:len(raw)-1]},
		{"plain chunk", []byte("not a shard at all, just bytes on disk")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ParseShard(tc.raw); !errors.Is(err, ErrCorruptShard) {
				t.Fatalf("err = %v, want ErrCorruptShard", err)
			}
		})
	}
}

func TestShardFrameRejectsBadGeometry(t *testing.T) {
	cases := []ShardHeader{
		{Kind: 9, Data: 2, Parity: 1},
		{Kind: KindErasure, Data: 0, Parity: 1},
		{Kind: KindErasure, Data: 2, Parity: 0},
		{Kind: KindErasure, Data: 2, Parity: 1, Index: 3},
		{Kind: KindErasure, Data: 2, Parity: 1, PayloadLen: -1},
	}

	for _, h := range cases {
		if _, err := h.Frame(nil); !errors.Is(err, ErrCorruptShard) {
			t.Fatalf("Frame(%+v) err = %v, want ErrCorruptShard", h, err)
		}
	}
}

func TestEncodeIntoReconstructsData(t *testing.T) {
	cases := []struct {
		name    string
		k, m    int
		size    int
		missing []int
	}{
		{"healthy", 3, 1, 10_000, nil},
		{"lost data shard", 3, 1, 10_000, []int{1}},
		{"lost two of 4+2", 4, 2, 1 << 20, []int{0, 3}},
		{"lost parity only", 2, 2, 777, []int{2, 3}},
		{"one byte", 3, 1, 1, []int{0}},
		{"empty", 3, 1, 0, []int{2}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enc, err := NewEncoder(tc.k, tc.m)
			if err != nil {
				t.Fatalf("NewEncoder: %v", err)
			}

			payload := make([]byte, tc.size)
			_, _ = rand.Read(payload)

			buf := make([]byte, enc.ShardSize(tc.size)*enc.Total())
			shards, err := enc.EncodeInto(buf, payload)
			if err != nil {
				t.Fatalf("EncodeInto: %v", err)
			}

			for _, i := range tc.missing {
				shards[i] = nil
			}
			if err := enc.ReconstructData(shards); err != nil {
				t.Fatalf("ReconstructData: %v", err)
			}

			var joined []byte
			for i := 0; i < tc.k; i++ {
				joined = append(joined, shards[i]...)
			}
			if !bytes.Equal(joined[:tc.size], payload) {
				t.Fatal("reconstructed payload differs")
			}
		})
	}
}

func TestEncodeIntoRejectsSmallBuffer(t *testing.T) {
	enc, err := NewEncoder(3, 1)
	if err != nil {
		t.Fatalf("NewEncoder: %v", err)
	}

	if _, err := enc.EncodeInto(make([]byte, 10), make([]byte, 100)); err == nil {
		t.Fatal("EncodeInto accepted a buffer too small for the shards")
	}
}
