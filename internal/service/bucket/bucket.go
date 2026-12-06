package bucket

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sync"
	"time"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/cockroachdb/pebble"
)

var (
	ErrBucketExists            = errors.New("bucket already exists")
	ErrBucketNotFound          = errors.New("bucket not found")
	ErrBucketNotEmpty          = errors.New("bucket not empty")
	ErrBucketHasPendingUploads = errors.New("bucket has pending multipart uploads")
	ErrBucketObjectLocked      = errors.New("bucket has object lock enabled")
)

const bucketLockStripes = 64

var bucketLocks [bucketLockStripes]sync.Mutex

func lockBucket(name string) func() {
	h := fnv.New32a()
	h.Write([]byte(name))
	mu := &bucketLocks[h.Sum32()%bucketLockStripes]
	mu.Lock()
	return mu.Unlock
}

func bucketKey(name string) []byte {
	return []byte("bucket:" + name)
}

type BucketInfo struct {
	Name                 string `json:"name"`
	CreatedAt            int64  `json:"created_at"`
	UpdatedAt            int64  `json:"updated_at"`
	Public               bool   `json:"public"`
	MaxBytes             int64  `json:"max_bytes"`
	MaxObjects           int64  `json:"max_objects"`
	VersioningEnabled    bool   `json:"versioning_enabled,omitempty"`
	VersioningConfigured bool   `json:"versioning_configured,omitempty"`
	ObjectLockEnabled    bool   `json:"object_lock_enabled,omitempty"`

	HasPolicy         bool               `json:"has_policy,omitempty"`
	PublicAccessBlock *PublicAccessBlock `json:"public_access_block,omitempty"`

	EmitEvents     bool `json:"emit_events,omitempty"`
	HasReplication bool `json:"has_replication,omitempty"`

	eventSettingsGen uint64
}

type CreateBucketRequest struct {
	Name              string `json:"name"`
	Public            bool   `json:"public"`
	ObjectLockEnabled bool   `json:"object_lock_enabled,omitempty"`
}

type CreateBucketResponse struct {
	*BucketInfo
}

type ListBucketsResponse struct {
	Buckets []BucketInfo `json:"buckets"`
	Count   int          `json:"count"`
}

type DeleteBucketRequest struct {
	Name  string `json:"name"`
	Force bool   `json:"force"`
}

func CreateBucket(req *CreateBucketRequest) (*CreateBucketResponse, error) {
	if err := BucketName(req.Name); err != nil {
		return nil, err
	}

	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	unlock := lockBucket(req.Name)
	defer unlock()

	key := bucketKey(req.Name)

	exists, err := db.Exist(key)
	if err != nil {
		return nil, fmt.Errorf("failed to check bucket existence: %w", err)
	}

	if exists {
		return nil, fmt.Errorf("%w: %s", ErrBucketExists, req.Name)
	}

	now := time.Now().UnixMilli()
	bucket := &BucketInfo{
		Name:      req.Name,
		CreatedAt: now,
		UpdatedAt: now,
		Public:    req.Public,
	}
	if req.ObjectLockEnabled {
		bucket.VersioningEnabled = true
		bucket.VersioningConfigured = true
		bucket.ObjectLockEnabled = true
	}

	ops, err := bucketCreationOps(bucket)
	if err != nil {
		return nil, err
	}
	usageOps, err := storage.UsageResetOps(req.Name, true)
	if err != nil {
		return nil, err
	}
	ops = append(ops, usageOps...)

	if err := db.ApplyBatch(ops); err != nil {
		return nil, fmt.Errorf("failed to store bucket %s: %w", req.Name, err)
	}

	return &CreateBucketResponse{BucketInfo: bucket}, nil
}

func ListBuckets() (*ListBucketsResponse, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	iter, err := db.NewIteratorWithPrefix([]byte("bucket:"))
	if err != nil {
		return nil, fmt.Errorf("failed to create iterator: %w", err)
	}
	defer iter.Close()

	var buckets []BucketInfo

	for iter.First(); iter.Valid(); iter.Next() {
		var bucket BucketInfo
		if err := json.Unmarshal(iter.Value(), &bucket); err != nil {
			continue
		}

		buckets = append(buckets, bucket)
	}

	return &ListBucketsResponse{
		Buckets: buckets,
		Count:   len(buckets),
	}, nil
}

func GetBucket(name string) (*BucketInfo, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	gen := eventSettingsGeneration.Load()
	bucket, err := cachedBuckets.Get(db, bucketKey(name), decodeBucketInfo)
	switch {
	case err == nil:
		bucket.eventSettingsGen = gen
		return &bucket, nil
	case errors.Is(err, pebble.ErrNotFound):
		return nil, fmt.Errorf("%w: %s", ErrBucketNotFound, name)
	case errors.Is(err, errBucketRecordCorrupt):
		return nil, err
	default:
		return nil, fmt.Errorf("get bucket %s: %w", name, err)
	}
}

var (
	cachedBuckets          = database.NewRecordCache[BucketInfo]()
	errBucketRecordCorrupt = errors.New("failed to unmarshal bucket")
)

func decodeBucketInfo(data []byte) (BucketInfo, error) {
	var bucket BucketInfo
	if err := json.Unmarshal(data, &bucket); err != nil {
		return bucket, fmt.Errorf("%w: %w", errBucketRecordCorrupt, err)
	}
	return bucket, nil
}

func DeleteBucket(req *DeleteBucketRequest) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	unlock := lockBucket(req.Name)
	defer unlock()

	exists, err := db.Exist(bucketKey(req.Name))
	if err != nil {
		return fmt.Errorf("failed to check bucket existence: %w", err)
	}

	if !exists {
		return fmt.Errorf("%w: %s", ErrBucketNotFound, req.Name)
	}

	if req.Force {
		info, err := GetBucket(req.Name)
		if err != nil {
			return fmt.Errorf("load bucket %s before force delete: %w", req.Name, err)
		}

		if info.ObjectLockEnabled {
			return fmt.Errorf("%w: %s. Force delete would bypass retention", ErrBucketObjectLocked, req.Name)
		}
	}

	objectKeys, err := listBucketObjectKeys(req.Name, req.Force)
	if err != nil {
		return err
	}
	if len(objectKeys) > 0 && !req.Force {
		return fmt.Errorf("%w: %s. Use force=true to delete", ErrBucketNotEmpty, req.Name)
	}

	if !req.Force {
		versions, _, vErr := storage.ScanBucketVersions(req.Name)
		if vErr != nil {
			return fmt.Errorf("failed to scan versions: %w", vErr)
		}
		if len(versions) > 0 {
			return fmt.Errorf("%w: %s. Use force=true to delete", ErrBucketNotEmpty, req.Name)
		}
		mpus, mErr := storage.ScanBucketMultiparts(req.Name)
		if mErr != nil {
			return fmt.Errorf("failed to scan multiparts: %w", mErr)
		}
		if len(mpus) > 0 {
			return fmt.Errorf("%w: %s. Use force=true to delete", ErrBucketHasPendingUploads, req.Name)
		}
	}

	if req.Force {
		_, versionKeys, vErr := storage.ScanBucketVersions(req.Name)
		if vErr != nil {
			return fmt.Errorf("failed to scan versions: %w", vErr)
		}
		if len(versionKeys) > 0 {
			if err := db.DeleteBatch(versionKeys); err != nil {
				return fmt.Errorf("failed to delete version records: %w", err)
			}
		}

		mpus, mpuErr := storage.ScanBucketMultiparts(req.Name)
		if mpuErr != nil {
			return fmt.Errorf("failed to scan mpu headers: %w", mpuErr)
		}
		for _, h := range mpus {
			if _, err := storage.DeleteMultipart(h.Bucket, h.Key, h.UploadID); err != nil {
				return fmt.Errorf("failed to delete mpu state: %w", err)
			}
		}
	}

	if err := deleteObjectPointers(req.Name, objectKeys); err != nil {
		return err
	}

	if err := deleteBucketRecords(db, req.Name); err != nil {
		return err
	}

	invalidateLoggingCache(req.Name)
	return nil
}

// listBucketObjectKeys lists the objects of the bucket across the cluster. Without all, it stops
// at the first one, which is enough to tell the bucket is not empty.
func listBucketObjectKeys(name string, all bool) ([]string, error) {
	prefix := storage.BucketMetadataPrefix(name)

	var keys []string
	err := storage.ActiveMetadataStore().ListRaw(prefix, "", func(k, _ []byte) bool {
		keys = append(keys, string(k[len(prefix):]))
		return all
	})
	if err != nil {
		return nil, fmt.Errorf("list objects of bucket %s: %w", name, err)
	}
	return keys, nil
}

// deleteObjectPointers removes the objects of a deleted bucket. In a cluster each one is deleted
// on its owners, so no copy outlives the bucket and shows up again if the bucket is recreated.
func deleteObjectPointers(name string, keys []string) error {
	if storage.MetadataStoreIsLocal() {
		if err := storage.DeleteBucketPointers(name, keys); err != nil {
			return fmt.Errorf("failed to delete bucket metadata: %w", err)
		}
		return nil
	}

	store := storage.ActiveMetadataStore()
	for _, key := range keys {
		if _, err := store.DeleteRaw(name, key); err != nil && !errors.Is(err, pebble.ErrNotFound) {
			return fmt.Errorf("delete object %s of bucket %s: %w", key, name, err)
		}
	}
	return nil
}

// deleteBucketRecords holds the pending delete lock of the bucket so that a replication failure
// recorded during the deletion cannot write back a pending delete of the removed bucket.
func deleteBucketRecords(db *database.PebbleDB, name string) error {
	unlock := lockPendingDeletes(name)
	defer unlock()

	pendingDeletes, _, err := pendingDeleteRemovals(name, func(string) bool { return true })
	if err != nil {
		return fmt.Errorf("list pending replication deletes of %s: %w", name, err)
	}

	usageOps, err := storage.UsageResetOps(name, false)
	if err != nil {
		return err
	}
	deleteRecords := func(accessOps []database.BatchOp) error {
		return db.ApplyBatch(slices.Concat(bucketRecordDeletions(name), pendingDeletes, usageOps, accessOps))
	}
	if err := auth.RevokeBucketAccess(name, deleteRecords); err != nil {
		return fmt.Errorf("delete bucket %s, its configuration and its credentials: %w", name, err)
	}
	forgetPendingDeleteCounts(name)
	return nil
}

func bucketCreationOps(info *BucketInfo) ([]database.BatchOp, error) {
	data, err := json.Marshal(info)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal bucket %s: %w", info.Name, err)
	}

	ops := []database.BatchOp{{Key: bucketKey(info.Name), Value: data}}
	if !info.ObjectLockEnabled {
		return ops, nil
	}

	lockData, err := json.Marshal(&ObjectLockConfig{Enabled: true})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal object lock config for %s: %w", info.Name, err)
	}
	return append(ops, database.BatchOp{Key: objectLockKey(info.Name), Value: lockData}), nil
}

func bucketRecordDeletions(name string) []database.BatchOp {
	keys := [][]byte{
		corsKey(name),
		lifecycleKey(name),
		encryptionKey(name),
		objectLockKey(name),
		taggingKey(name),
		ownershipKey(name),
		loggingKey(name),
		websiteKey(name),
		policyKey(name),
		notificationKey(name),
		replicationKey(name),
		remoteTargetsKey(name),
		ReplicationResyncKey(name),
		ReplicationHealKey(name),
		bucketKey(name),
	}
	keys = append(keys, configurationKeys(name)...)

	ops := make([]database.BatchOp, len(keys))
	for i, key := range keys {
		ops[i] = database.BatchOp{Key: key, Delete: true}
	}
	return ops
}

func updateBucketInfo(name string, mutate func(*BucketInfo)) (*BucketInfo, error) {
	return updateBucketInfoChecked(name, func(info *BucketInfo) error {
		mutate(info)
		return nil
	})
}

func updateBucketInfoChecked(name string, mutate func(*BucketInfo) error) (*BucketInfo, error) {
	unlock := lockBucket(name)
	defer unlock()

	info, err := GetBucket(name)
	if err != nil {
		return nil, err
	}

	if err := mutate(info); err != nil {
		return nil, err
	}
	info.UpdatedAt = time.Now().UnixMilli()

	if err := putBucketInfo(info); err != nil {
		return nil, err
	}
	return info, nil
}

func putBucketInfo(info *BucketInfo) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	data, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("marshal bucket %s: %w", info.Name, err)
	}

	if err := db.Put(bucketKey(info.Name), data); err != nil {
		return fmt.Errorf("store bucket %s: %w", info.Name, err)
	}
	return nil
}
