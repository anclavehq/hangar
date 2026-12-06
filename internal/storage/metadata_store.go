package storage

import (
	"sync"

	"github.com/anclavehq/hangar/internal/database"
)

const metadataPrefix = "metadata:"

type MetadataStore interface {
	GetRaw(bucket, key string) ([]byte, error)
	PutRaw(bucket, key string, raw []byte) error
	DeleteRaw(bucket, key string) ([]byte, error)
	ListRaw(prefix, start string, fn func(key, val []byte) bool) error
}

type LocalMetadataStore struct{}

// KeyLocker is a metadata store whose writers run on several nodes: it serialises the writes of
// all of them to one key.
type KeyLocker interface {
	LockKey(bucket, key string) (func(), error)
}

func LockObjectKey(bucket, key string) (func(), error) {
	if locker, ok := ActiveMetadataStore().(KeyLocker); ok {
		return locker.LockKey(bucket, key)
	}
	return func() {}, nil
}

func BucketMetadataPrefix(bucket string) string {
	return string(LocalMetadataStore{}.key(bucket, ""))
}

func MetadataStoreIsLocal() bool {
	_, local := ActiveMetadataStore().(LocalMetadataStore)
	return local
}

func (LocalMetadataStore) key(bucket, k string) []byte {
	if bucket == "" {
		return []byte(metadataPrefix + k)
	}
	return []byte(metadataPrefix + bucket + "/" + k)
}

func (s LocalMetadataStore) GetRaw(bucket, key string) ([]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}
	return db.Get(s.key(bucket, key))
}

func (s LocalMetadataStore) PutRaw(bucket, key string, raw []byte) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}
	return applyPointerChanges(db, bucket, []pointerChange{{key: key, value: raw}}, nil)
}

// ApplyRaw writes or removes the pointer of bucket/key together with ops in one batch, and keeps
// the bucket usage counters in step.
func (s LocalMetadataStore) ApplyRaw(bucket, key string, raw []byte, remove bool, ops []database.BatchOp) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}
	return applyPointerChanges(db, bucket, []pointerChange{{key: key, value: raw, remove: remove}}, ops)
}

func (s LocalMetadataStore) DeleteRaw(bucket, key string) ([]byte, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, ErrDatabaseClosed
	}
	return deletePointer(db, bucket, key)
}

// ListRaw calls fn with each record whose key starts with prefix, in key order from start on.
func (s LocalMetadataStore) ListRaw(prefix, start string, fn func(key, val []byte) bool) error {
	db := database.LocalStore()
	if db == nil {
		return ErrDatabaseClosed
	}
	it, err := db.NewIteratorWithPrefix([]byte(prefix))
	if err != nil {
		return err
	}
	defer it.Close()
	for it.SeekGE([]byte(max(prefix, start))); it.Valid(); it.Next() {
		if !fn(it.Key(), it.Value()) {
			return nil
		}
	}
	return it.Error()
}

var (
	metadataMu    sync.RWMutex
	metadataStore MetadataStore = LocalMetadataStore{}
)

func ActiveMetadataStore() MetadataStore {
	metadataMu.RLock()
	defer metadataMu.RUnlock()
	return metadataStore
}

func SetMetadataStore(s MetadataStore) {
	metadataMu.Lock()
	defer metadataMu.Unlock()
	if s == nil {
		metadataStore = LocalMetadataStore{}
		return
	}
	metadataStore = s
}
