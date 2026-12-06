package cluster

import (
	"encoding/json"
	"io"

	"github.com/anclavehq/hangar/internal/storage"
)

type localChunkAdapter struct{}

func (localChunkAdapter) PutChunk(hash string, payload []byte) error {
	return storage.LocalChunkStore{}.PutRaw(hash, payload)
}

func (localChunkAdapter) OpenChunk(hash string) (io.ReadCloser, error) {
	return storage.LocalChunkStore{}.OpenRaw(hash)
}

func (localChunkAdapter) HasChunk(hash string) (bool, error) {
	return storage.LocalChunkStore{}.Exists(hash)
}

func (localChunkAdapter) TouchChunk(hash string) (bool, error) {
	return storage.LocalChunkStore{}.Touch(hash)
}

func (localChunkAdapter) DeleteChunkReplica(hash string) error {
	return storage.LocalChunkStore{}.Delete(hash)
}

type localLayoutAdapter struct{}

func (localLayoutAdapter) GetLayout(version uint64) ([]byte, error) {
	l, err := GetLayout(version)
	if err != nil {
		return nil, err
	}
	return json.Marshal(l)
}
