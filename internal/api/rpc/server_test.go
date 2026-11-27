package rpc

import (
	"context"
	"testing"

	"storj.io/drpc/drpcerr"
)

func TestServerImplementsInterface(t *testing.T) {
	var s DRPCClusterServer = NewServer(nil)
	if s == nil {
		t.Fatal("NewServer returned nil")
	}
}

func TestUnimplementedHandshake(t *testing.T) {
	s := NewServer(nil)
	_, err := s.Handshake(context.Background(), &Hello{NodeId: "n1"})
	if err == nil {
		t.Fatal("Handshake: want error, got nil")
	}
	if drpcerr.Code(err) != drpcerr.Unimplemented {
		t.Fatalf("Handshake: want drpcerr.Unimplemented, got code=%d err=%v", drpcerr.Code(err), err)
	}
}

func TestUnimplementedGetMetadata(t *testing.T) {
	s := NewServer(nil)
	_, err := s.GetMetadata(context.Background(), &MetadataKey{Bucket: "b", Key: "k"})
	if err == nil {
		t.Fatal("GetMetadata: want error, got nil")
	}
	if drpcerr.Code(err) != drpcerr.Unimplemented {
		t.Fatalf("GetMetadata: want drpcerr.Unimplemented, got code=%d", drpcerr.Code(err))
	}
}

func TestUnimplementedAck(t *testing.T) {
	s := NewServer(nil)
	_, err := s.DeleteChunkReplica(context.Background(), &ChunkRef{Hash: "abc"})
	if err == nil {
		t.Fatal("DeleteChunkReplica: want error, got nil")
	}
	if drpcerr.Code(err) != drpcerr.Unimplemented {
		t.Fatalf("DeleteChunkReplica: want drpcerr.Unimplemented, got code=%d", drpcerr.Code(err))
	}
}

func TestRefDeltaRPCsAreNoOps(t *testing.T) {
	s := NewServer(nil)

	tests := []struct {
		name string
		call func(context.Context, *RefDelta) (*Ack, error)
	}{
		{"IncRefs", s.IncRefs},
		{"DecRefs", s.DecRefs},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ack, err := tt.call(context.Background(), &RefDelta{OpId: "op", Hashes: []string{"abc"}})
			if err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
			if !ack.Ok {
				t.Fatalf("%s: ack not ok: %s", tt.name, ack.Error)
			}
		})
	}
}
