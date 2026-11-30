package main

import (
	"sort"
	"time"

	"github.com/anclavehq/hangar/tools/upgradetest/harness"
)

const (
	sseNone     = ""
	sseS3       = "AES256"
	sseCustomer = "SSE-C"
)

type LockSpec struct {
	Mode        string    `json:"mode,omitempty"`
	RetainUntil time.Time `json:"retain_until"`
	LegalHold   bool      `json:"legal_hold,omitempty"`
}

type ObjectSpec struct {
	Content      harness.Content   `json:"content"`
	PartSizes    []int64           `json:"part_sizes,omitempty"`
	ContentType  string            `json:"content_type,omitempty"`
	CacheControl string            `json:"cache_control,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	Tags         map[string]string `json:"tags,omitempty"`
	SSE          string            `json:"sse,omitempty"`
	SSECKey      []byte            `json:"ssec_key,omitempty"`
	Lock         *LockSpec         `json:"lock,omitempty"`
	ViaHTTPAPI   bool              `json:"via_http_api,omitempty"`
	RawHTTPPath  bool              `json:"raw_http_path,omitempty"`
}

type ObjectState struct {
	Spec       ObjectSpec `json:"spec"`
	SHA256     string     `json:"sha256"`
	ETag       string     `json:"etag"`
	ObjectHash string     `json:"object_hash,omitempty"`
	Legacy     bool       `json:"legacy"`
}

type Version struct {
	ID           string       `json:"id"`
	DeleteMarker bool         `json:"delete_marker"`
	Object       *ObjectState `json:"object,omitempty"`
}

type BucketModel struct {
	Name      string               `json:"name"`
	Versioned bool                 `json:"versioned"`
	Keys      map[string][]Version `json:"keys"`
}

type PendingUpload struct {
	Bucket        string     `json:"bucket"`
	Key           string     `json:"key"`
	UploadID      string     `json:"upload_id"`
	Spec          ObjectSpec `json:"spec"`
	UploadedParts []string   `json:"uploaded_parts"`
}

type TokenGrant struct {
	Bucket      string   `json:"bucket"`
	Token       string   `json:"token"`
	Permissions []string `json:"permissions"`
}

type Model struct {
	Buckets   map[string]*BucketModel      `json:"buckets"`
	Pending   []PendingUpload              `json:"pending"`
	Tokens    []TokenGrant                 `json:"tokens"`
	S3Keys    []harness.S3Key              `json:"s3_keys"`
	Snapshots map[string]map[string]string `json:"snapshots"`
}

func newModel() *Model {
	return &Model{
		Buckets:   map[string]*BucketModel{},
		Snapshots: map[string]map[string]string{},
	}
}

func (m *Model) bucket(name string) *BucketModel {
	return m.Buckets[name]
}

func (m *Model) addBucket(name string, versioned bool) *BucketModel {
	b := &BucketModel{Name: name, Versioned: versioned, Keys: map[string][]Version{}}
	m.Buckets[name] = b
	return b
}

func (m *Model) sortedBucketNames() []string {
	names := make([]string, 0, len(m.Buckets))
	for name := range m.Buckets {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (b *BucketModel) recordPut(key, versionID string, state *ObjectState) {
	v := Version{ID: versionID, Object: state}
	if !b.Versioned {
		b.Keys[key] = []Version{v}
		return
	}
	b.Keys[key] = append(b.Keys[key], v)
}

func (b *BucketModel) recordDelete(key, markerID string) {
	if !b.Versioned {
		delete(b.Keys, key)
		return
	}
	b.Keys[key] = append(b.Keys[key], Version{ID: markerID, DeleteMarker: true})
}

func (b *BucketModel) current(key string) *ObjectState {
	versions := b.Keys[key]
	if len(versions) == 0 {
		return nil
	}
	latest := versions[len(versions)-1]
	if latest.DeleteMarker {
		return nil
	}
	return latest.Object
}

func (b *BucketModel) currentKeys() []string {
	keys := make([]string, 0, len(b.Keys))
	for key := range b.Keys {
		if b.current(key) != nil {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}
