package cluster

import (
	"bytes"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const (
	snapshotChunkRecords = 256
	snapshotChunkBytes   = 1 << 20
)

type prefixReader interface {
	NewIteratorWithPrefix(prefix []byte) (*database.Iterator, error)
}

type stateIterator struct {
	reader   prefixReader
	prefixes [][]byte
	prefix   int
	records  *database.Iterator
	states   *database.Iterator
	current  *rpc.SnapshotRecord
	err      error
}

func newStateIterator(reader prefixReader, prefixes [][]byte) *stateIterator {
	return &stateIterator{reader: reader, prefixes: prefixes, prefix: -1}
}

func (s *stateIterator) close() {
	if s.records != nil {
		_ = s.records.Close()
		_ = s.states.Close()
		s.records, s.states = nil, nil
	}
}

func (s *stateIterator) openPrefix() bool {
	if s.records != nil {
		if err := errors.Join(s.records.Error(), s.states.Error()); err != nil {
			s.err = fmt.Errorf("iterate %q: %w", s.prefixes[s.prefix], err)
			return false
		}
	}
	s.close()
	s.prefix++
	if s.prefix >= len(s.prefixes) {
		return false
	}

	prefix := s.prefixes[s.prefix]
	records, err := s.reader.NewIteratorWithPrefix(prefix)
	if err != nil {
		s.err = fmt.Errorf("iterate %q: %w", prefix, err)
		return false
	}
	states, err := s.reader.NewIteratorWithPrefix(recordStateKey(prefix))
	if err != nil {
		_ = records.Close()
		s.err = fmt.Errorf("iterate states of %q: %w", prefix, err)
		return false
	}

	records.First()
	states.First()
	s.records, s.states = records, states
	return true
}

func (s *stateIterator) next() bool {
	s.current = nil
	if s.err != nil {
		return false
	}

	for s.records == nil || (!s.records.Valid() && !s.states.Valid()) {
		if !s.openPrefix() {
			return false
		}
	}

	var recordKey, stateKey []byte
	if s.records.Valid() {
		recordKey = s.records.Key()
	}
	if s.states.Valid() {
		stateKey = s.states.Key()[len(recordStatePrefix):]
	}

	record := &rpc.SnapshotRecord{}
	takeRecord := recordKey != nil && (stateKey == nil || bytes.Compare(recordKey, stateKey) <= 0)
	takeState := stateKey != nil && (recordKey == nil || bytes.Compare(stateKey, recordKey) <= 0)

	if takeRecord {
		record.Key = bytes.Clone(recordKey)
		record.Value = bytes.Clone(s.records.Value())
		s.records.Next()
	}
	if takeState {
		record.Key = bytes.Clone(stateKey)
		record.State = &rpc.RecordState{}
		if err := proto.Unmarshal(s.states.Value(), record.State); err != nil {
			s.err = fmt.Errorf("decode state of %q: %w", stateKey, err)
			return false
		}
		s.states.Next()
	}

	s.current = record
	return true
}

func (l *replicationLog) snapshot(send func(*rpc.ReplicationSnapshotChunk) error) error {
	self := l.selfCursor()

	snap, err := l.db.NewSnapshot()
	if err != nil {
		return fmt.Errorf("snapshot replicated settings: %w", err)
	}
	defer func() { _ = snap.Close() }()

	cursors, err := readCursors(snap)
	if err != nil {
		return err
	}

	chunk := &rpc.ReplicationSnapshotChunk{Cursors: append(cursors, self)}
	size := 0

	it := newStateIterator(snap, ReplicatedPrefixes)
	defer it.close()
	for it.next() {
		recordSize := len(it.current.Key) + len(it.current.Value)
		if len(chunk.Records) > 0 && (len(chunk.Records) == snapshotChunkRecords || size+recordSize > snapshotChunkBytes) {
			if err := send(chunk); err != nil {
				return err
			}
			chunk, size = &rpc.ReplicationSnapshotChunk{}, 0
		}
		chunk.Records = append(chunk.Records, it.current)
		size += recordSize
	}
	if it.err != nil {
		return it.err
	}
	return send(chunk)
}

func readCursors(reader prefixReader) ([]*rpc.ReplicationCursor, error) {
	it, err := reader.NewIteratorWithPrefix([]byte(cursorPrefix))
	if err != nil {
		return nil, fmt.Errorf("read replication cursors: %w", err)
	}
	defer it.Close()

	var cursors []*rpc.ReplicationCursor
	for it.First(); it.Valid(); it.Next() {
		cursor := &rpc.ReplicationCursor{}
		if err := proto.Unmarshal(it.Value(), cursor); err != nil {
			return nil, fmt.Errorf("decode replication cursor %q: %w", it.Key(), err)
		}
		cursors = append(cursors, cursor)
	}
	return cursors, it.Error()
}
