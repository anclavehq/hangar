package rpc

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"storj.io/drpc"
)

type recordingChunks struct {
	touched []string
}

func (r *recordingChunks) PutChunk(hash string, _ []byte) error {
	r.touched = append(r.touched, hash)
	return nil
}

func (r *recordingChunks) OpenChunk(hash string) (io.ReadCloser, error) {
	r.touched = append(r.touched, hash)
	return io.NopCloser(bytes.NewReader([]byte("x"))), nil
}

func (r *recordingChunks) HasChunk(hash string) (bool, error) {
	r.touched = append(r.touched, hash)
	return true, nil
}

func (r *recordingChunks) TouchChunk(hash string) (bool, error) {
	r.touched = append(r.touched, hash)
	return true, nil
}

func (r *recordingChunks) DeleteChunkReplica(hash string) error {
	r.touched = append(r.touched, hash)
	return nil
}

type putChunkStream struct {
	drpc.Stream
	msgs []*ChunkData
	ack  *PutChunkAck
}

func (s *putChunkStream) Recv() (*ChunkData, error) {
	if len(s.msgs) == 0 {
		return nil, io.EOF
	}
	m := s.msgs[0]
	s.msgs = s.msgs[1:]
	return m, nil
}

func (s *putChunkStream) SendAndClose(ack *PutChunkAck) error {
	s.ack = ack
	return nil
}

type getChunkStream struct {
	drpc.Stream
}

func (getChunkStream) Send(*ChunkData) error { return nil }

func TestChunkRPCsRejectInvalidHashes(t *testing.T) {
	digest := strings.Repeat("ab", 32)

	tests := []struct {
		name  string
		hash  string
		valid bool
	}{
		{name: "legacy digest", hash: digest, valid: true},
		{name: "v1 chunk id", hash: digest + ".v1", valid: true},
		{name: "ec shard key", hash: digest + ".v1_s3", valid: true},
		{name: "v3 chunk id", hash: digest[:32] + ".v3", valid: true},
		{name: "v3 collision probe id", hash: digest[:32] + "-3.v3", valid: true},
		{name: "v3 ec shard key", hash: digest[:32] + ".v3_s2", valid: true},
		{name: "v3 collision probe ec shard key", hash: digest[:32] + "-3.v3_s2", valid: true},
		{name: "v3 with full digest", hash: digest + ".v3", valid: false},
		{name: "v3 probe zero", hash: digest[:32] + "-0.v3", valid: false},
		{name: "v3 probe with traversal", hash: digest[:32] + "-1/../x.v3", valid: false},
		{name: "v3 shard before probe", hash: digest[:32] + "_s2-3.v3", valid: false},
		{name: "path traversal", hash: "../../../../etc/passwd", valid: false},
		{name: "short hash", hash: "ab", valid: false},
		{name: "non hex digest", hash: strings.Repeat("zz", 32), valid: false},
		{name: "digest with slash suffix", hash: digest + "/../x", valid: false},
		{name: "shard key without index", hash: digest + "_s", valid: false},
		{name: "shard key with traversal", hash: digest + "_s1/../../x", valid: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunks := &recordingChunks{}
			s := NewServer(nil)
			s.Chunks = chunks

			put := &putChunkStream{msgs: []*ChunkData{{Hash: tc.hash, Payload: []byte("p"), Last: true}}}
			if err := s.PutChunk(put); err != nil {
				t.Fatalf("PutChunk: %v", err)
			}
			if put.ack.Stored != tc.valid {
				t.Errorf("PutChunk stored=%v want %v (error %q)", put.ack.Stored, tc.valid, put.ack.Error)
			}

			getErr := s.GetChunk(&ChunkRef{Hash: tc.hash}, getChunkStream{})
			if (getErr == nil) != tc.valid {
				t.Errorf("GetChunk err=%v want valid=%v", getErr, tc.valid)
			}

			_, hasErr := s.HasChunk(context.Background(), &ChunkRef{Hash: tc.hash})
			if (hasErr == nil) != tc.valid {
				t.Errorf("HasChunk err=%v want valid=%v", hasErr, tc.valid)
			}

			_, touchErr := s.HasChunk(context.Background(), &ChunkRef{Hash: tc.hash, Touch: true})
			if (touchErr == nil) != tc.valid {
				t.Errorf("HasChunk with touch err=%v want valid=%v", touchErr, tc.valid)
			}

			_, batchErr := s.HasChunks(context.Background(), &ChunkRefBatch{Refs: []*ChunkRef{{Hash: tc.hash}}})
			if (batchErr == nil) != tc.valid {
				t.Errorf("HasChunks err=%v want valid=%v", batchErr, tc.valid)
			}

			ack, err := s.DeleteChunkReplica(context.Background(), &ChunkRef{Hash: tc.hash})
			if err != nil {
				t.Fatalf("DeleteChunkReplica: %v", err)
			}
			if ack.Ok != tc.valid {
				t.Errorf("DeleteChunkReplica ok=%v want %v", ack.Ok, tc.valid)
			}

			if !tc.valid && len(chunks.touched) > 0 {
				t.Errorf("invalid hash reached the chunk handler: %v", chunks.touched)
			}
		})
	}
}
