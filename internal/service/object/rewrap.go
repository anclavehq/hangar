package object

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/sse"
	"github.com/anclavehq/hangar/internal/storage"
)

const (
	RewrapIdle    = "idle"
	RewrapRunning = "running"
	RewrapDone    = "done"
	RewrapFailed  = "failed"

	rewrapPhaseCurrent  = "current"
	rewrapPhaseVersions = "versions"

	rewrapStateKey  = "kmsrewrap:state"
	rewrapBatchSize = 256
)

var (
	ErrRewrapRunning          = errors.New("a kms rewrap job is already running")
	ErrRewrapNotStarted       = errors.New("kms rewrap worker is not running")
	ErrRewrapBucketNotFound   = errors.New("kms rewrap bucket not found")
	errRewrapNoNewerVersion   = errors.New("data key already sealed under the latest version")
	errRewrapNotEnvelopeKeyed = errors.New("object has no sealed data key")
	errRewrapTakenOver        = errors.New("another node took the kms rewrap job over")
)

type RewrapCursor struct {
	Bucket        string `json:"bucket,omitempty"`
	Phase         string `json:"phase,omitempty"`
	AfterKey      string `json:"after_key,omitempty"`
	VersionCursor []byte `json:"version_cursor,omitempty"`
}

type RewrapStatus struct {
	State      string       `json:"state"`
	Node       string       `json:"node,omitempty"`
	Bucket     string       `json:"bucket,omitempty"`
	Cursor     RewrapCursor `json:"cursor"`
	Scanned    int64        `json:"scanned"`
	Rewrapped  int64        `json:"rewrapped"`
	Failed     int64        `json:"failed"`
	LastError  string       `json:"last_error,omitempty"`
	StartedAt  int64        `json:"started_at,omitempty"`
	FinishedAt int64        `json:"finished_at,omitempty"`
}

type Rewrapper struct {
	ctx context.Context

	mu      sync.Mutex
	running bool
	wg      sync.WaitGroup
}

var (
	rewrapperMu sync.RWMutex
	rewrapper   *Rewrapper

	rewrapNodes atomic.Pointer[rewrapCluster]
)

// rewrapCluster tells the rewrap job which node runs it. In cluster mode its state is a cluster-wide
// setting every node reads, and only the node that started the job resumes it.
type rewrapCluster struct {
	self  string
	alive func(node string) bool
}

func SetRewrapCluster(self string, alive func(node string) bool) {
	rewrapNodes.Store(&rewrapCluster{self: self, alive: alive})
}

func rewrapSelf() string {
	if c := rewrapNodes.Load(); c != nil {
		return c.self
	}
	return ""
}

func rewrapRunsElsewhere(status RewrapStatus) bool {
	c := rewrapNodes.Load()
	if c == nil || status.State != RewrapRunning || status.Node == "" || status.Node == c.self {
		return false
	}
	return c.alive(status.Node)
}

func StartKMSRewrapper(ctx context.Context) (*Rewrapper, error) {
	r := &Rewrapper{ctx: ctx}

	rewrapperMu.Lock()
	rewrapper = r
	rewrapperMu.Unlock()

	status, err := loadRewrapStatus()
	if err != nil {
		return r, err
	}
	if status.State == RewrapRunning && (status.Node == "" || status.Node == rewrapSelf()) {
		r.launch(status)
	}
	return r, nil
}

func (r *Rewrapper) Wait() {
	r.wg.Wait()
}

func activeRewrapper() (*Rewrapper, error) {
	rewrapperMu.RLock()
	defer rewrapperMu.RUnlock()

	if rewrapper == nil {
		return nil, ErrRewrapNotStarted
	}
	return rewrapper, nil
}

func StartKMSRewrap(ctx context.Context, bucketName string) (RewrapStatus, error) {
	r, err := activeRewrapper()
	if err != nil {
		return RewrapStatus{}, err
	}
	return r.Start(ctx, bucketName)
}

func (r *Rewrapper) Start(ctx context.Context, bucketName string) (RewrapStatus, error) {
	if bucketName != "" {
		if _, err := bucket.GetBucket(bucketName); err != nil {
			return RewrapStatus{}, fmt.Errorf("%w: %s", ErrRewrapBucketNotFound, bucketName)
		}
	}

	key, err := sse.KeyStatus(ctx, sse.DefaultKeyID())
	if err != nil && !errors.Is(err, sse.ErrKMSKeyNotFound) {
		return RewrapStatus{}, fmt.Errorf("kms rewrap: %w", err)
	}
	if err == nil && key.LatestVersion == 0 {
		return RewrapStatus{}, fmt.Errorf("%w: the %s backend has no key versions", sse.ErrKMSOperationUnsupported, sse.ActiveBackend().Name())
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return RewrapStatus{}, ErrRewrapRunning
	}

	status, err := loadRewrapStatus()
	if err != nil {
		return RewrapStatus{}, err
	}
	if rewrapRunsElsewhere(status) {
		return RewrapStatus{}, fmt.Errorf("%w on node %s", ErrRewrapRunning, status.Node)
	}

	resumable := (status.State == RewrapRunning || status.State == RewrapFailed) && status.Bucket == bucketName && status.Cursor.Bucket != ""
	if !resumable {
		status = RewrapStatus{Bucket: bucketName}
	}
	status.State = RewrapRunning
	status.Node = rewrapSelf()
	status.LastError = ""
	status.FinishedAt = 0
	if status.StartedAt == 0 {
		status.StartedAt = time.Now().UnixMilli()
	}

	if err := saveRewrapStatus(status); err != nil {
		return RewrapStatus{}, err
	}

	r.launchLocked(status)
	return status, nil
}

func (r *Rewrapper) launch(status RewrapStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.running {
		r.launchLocked(status)
	}
}

func (r *Rewrapper) launchLocked(status RewrapStatus) {
	r.running = true
	r.wg.Add(1)

	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			r.running = false
			r.mu.Unlock()
		}()

		runRewrap(r.ctx, status)
	}()
}

func KMSRewrapStatus() (RewrapStatus, error) {
	return loadRewrapStatus()
}

func runRewrap(ctx context.Context, status RewrapStatus) RewrapStatus {
	job := &rewrapJob{status: status, latest: map[string]int64{}}

	err := job.run(ctx)
	switch {
	case ctx.Err() != nil, errors.Is(err, errRewrapTakenOver):
		return job.status
	case err != nil:
		job.status.State = RewrapFailed
		job.status.LastError = err.Error()
	case job.status.Failed > 0:
		job.status.State = RewrapFailed
		job.status.Cursor = RewrapCursor{}
	default:
		job.status.State = RewrapDone
		job.status.Cursor = RewrapCursor{}
	}
	job.status.FinishedAt = time.Now().UnixMilli()

	if saveErr := saveRewrapStatus(job.status); saveErr != nil {
		job.status.LastError = errors.Join(err, saveErr).Error()
	}
	return job.status
}

type rewrapJob struct {
	status RewrapStatus
	latest map[string]int64
	last   resealedKey
}

type resealedKey struct {
	from []byte
	to   sse.SealedKey
}

func (j *rewrapJob) run(ctx context.Context) error {
	buckets, err := rewrapBuckets(j.status.Bucket)
	if err != nil {
		return err
	}

	for _, name := range buckets {
		if j.status.Cursor.Bucket != "" && name < j.status.Cursor.Bucket {
			continue
		}
		if j.status.Cursor.Bucket != name {
			j.status.Cursor = RewrapCursor{Bucket: name, Phase: rewrapPhaseCurrent}
		}

		if err := j.rewrapBucket(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

func rewrapBuckets(only string) ([]string, error) {
	if only != "" {
		return []string{only}, nil
	}

	list, err := bucket.ListBuckets()
	if err != nil {
		return nil, fmt.Errorf("kms rewrap: list buckets: %w", err)
	}

	names := make([]string, 0, len(list.Buckets))
	for _, b := range list.Buckets {
		names = append(names, b.Name)
	}
	slices.Sort(names)
	return names, nil
}

func (j *rewrapJob) rewrapBucket(ctx context.Context, bucketName string) error {
	if j.status.Cursor.Phase == rewrapPhaseCurrent {
		if err := j.rewrapCurrent(ctx, bucketName); err != nil {
			return err
		}
		j.status.Cursor.Phase = rewrapPhaseVersions
		j.status.Cursor.AfterKey = ""
		if err := saveRewrapStatus(j.status); err != nil {
			return err
		}
	}
	return j.rewrapVersions(ctx, bucketName)
}

func (j *rewrapJob) rewrapCurrent(ctx context.Context, bucketName string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		batch, err := storage.ScanBucketMetadata(bucketName, j.status.Cursor.AfterKey, rewrapBatchSize)
		if err != nil {
			return fmt.Errorf("kms rewrap: scan %s: %w", bucketName, err)
		}
		if len(batch) == 0 {
			return nil
		}

		for _, m := range batch {
			if err := j.rewrapRecord(ctx, bucketName, m, ""); err != nil {
				return j.stop(err)
			}
			j.status.Cursor.AfterKey = m.Key
		}

		if err := j.save(); err != nil {
			return err
		}
	}
}

// save records the progress of the job, unless another node took it over after this one stopped
// answering.
func (j *rewrapJob) save() error {
	stored, err := loadRewrapStatus()
	if err != nil {
		return err
	}
	if stored.Node != j.status.Node {
		return errRewrapTakenOver
	}
	return saveRewrapStatus(j.status)
}

func (j *rewrapJob) stop(cause error) error {
	if err := saveRewrapStatus(j.status); err != nil {
		return errors.Join(cause, err)
	}
	return cause
}

func (j *rewrapJob) rewrapVersions(ctx context.Context, bucketName string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		scanned, failed := j.status.Scanned, j.status.Failed

		var halted error
		next, err := storage.ScanObjectVersionGroups(bucketName, j.status.Cursor.VersionCursor, rewrapBatchSize, func(versions []*storage.Metadatas) {
			if halted != nil || len(versions) == 0 {
				return
			}

			currentID, err := currentVersionID(bucketName, versions[0].Key)
			if err != nil {
				halted = err
				return
			}

			for _, m := range versions {
				if halted != nil {
					return
				}
				if m.VersionID == currentID {
					continue
				}
				halted = j.rewrapRecord(ctx, bucketName, m, m.VersionID)
			}
		})
		if err != nil {
			return fmt.Errorf("kms rewrap: scan versions of %s: %w", bucketName, err)
		}
		if halted != nil {
			j.status.Scanned, j.status.Failed = scanned, failed
			return j.stop(halted)
		}

		j.status.Cursor.VersionCursor = next
		if err := j.save(); err != nil {
			return err
		}
		if next == nil {
			return nil
		}
	}
}

func (j *rewrapJob) rewrapRecord(ctx context.Context, bucketName string, m *storage.Metadatas, versionID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	err := j.resealRecord(ctx, bucketName, m, versionID)
	switch {
	case err == nil:
		j.status.Scanned++
		return nil
	case retryableRewrapError(err):
		return fmt.Errorf("kms rewrap %s/%s: %w", bucketName, m.Key, err)
	}

	j.status.Scanned++
	j.status.Failed++
	j.status.LastError = fmt.Sprintf("%s/%s: %v", bucketName, m.Key, err)
	return nil
}

func (j *rewrapJob) resealRecord(ctx context.Context, bucketName string, m *storage.Metadatas, versionID string) error {
	if len(m.SSESealedKey) == 0 {
		return nil
	}

	_, err := mutateMetadata(bucketName, m.Key, versionID, func(cur *storage.Metadatas) error {
		return j.reseal(ctx, bucketName, cur)
	})
	switch {
	case err == nil:
		j.status.Rewrapped++
		return nil
	case errors.Is(err, errRewrapNoNewerVersion), errors.Is(err, errRewrapNotEnvelopeKeyed),
		errors.Is(err, storage.ErrMetadataNotFound), errors.Is(err, storage.ErrVersionNotFound):
		return nil
	}
	return err
}

func currentVersionID(bucketName, key string) (string, error) {
	cur, err := storage.GetMetadataFromBucket(bucketName, key)
	switch {
	case err == nil:
		return cur.VersionID, nil
	case errors.Is(err, storage.ErrMetadataNotFound):
		return "", nil
	}
	return "", fmt.Errorf("kms rewrap: load current %s/%s: %w", bucketName, key, err)
}

func retryableRewrapError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, sse.ErrKMSUnavailable) || errors.Is(err, storage.ErrDatabaseClosed)
}

func (j *rewrapJob) reseal(ctx context.Context, bucketName string, m *storage.Metadatas) error {
	if len(m.SSESealedKey) == 0 {
		return errRewrapNotEnvelopeKeyed
	}

	latest, err := j.latestVersion(ctx, m.SSEKeyID)
	if err != nil {
		return err
	}
	if m.SSEKeyVersion >= latest {
		return errRewrapNoNewerVersion
	}

	if bytes.Equal(j.last.from, m.SSESealedKey) {
		m.SSESealedKey = j.last.to.Sealed
		m.SSEKeyVersion = j.last.to.Version
		return nil
	}

	encCtx, err := encryptionContext(bucketName, m.Key, m.SSEContext)
	if err != nil {
		return err
	}

	resealed, err := sse.RewrapDataKey(ctx, m.SSEKeyID, m.SSESealedKey, encCtx)
	if err != nil {
		return kmsError(err)
	}

	j.last = resealedKey{from: m.SSESealedKey, to: resealed}
	m.SSESealedKey = resealed.Sealed
	m.SSEKeyVersion = resealed.Version
	return nil
}

func (j *rewrapJob) latestVersion(ctx context.Context, keyID string) (int64, error) {
	if v, ok := j.latest[keyID]; ok {
		return v, nil
	}

	k, err := sse.KeyStatus(ctx, keyID)
	if err != nil {
		return 0, fmt.Errorf("kms key %s: %w", keyID, err)
	}
	j.latest[keyID] = k.LatestVersion
	return k.LatestVersion, nil
}

func loadRewrapStatus() (RewrapStatus, error) {
	db := database.LocalStore()
	if db == nil {
		return RewrapStatus{}, storage.ErrDatabaseClosed
	}

	raw, err := db.Get([]byte(rewrapStateKey))
	if errors.Is(err, pebble.ErrNotFound) {
		return RewrapStatus{State: RewrapIdle}, nil
	}
	if err != nil {
		return RewrapStatus{}, fmt.Errorf("load kms rewrap state: %w", err)
	}

	var status RewrapStatus
	if err := json.Unmarshal(raw, &status); err != nil {
		return RewrapStatus{}, fmt.Errorf("decode kms rewrap state: %w", err)
	}
	return status, nil
}

func saveRewrapStatus(status RewrapStatus) error {
	db := database.LocalStore()
	if db == nil {
		return storage.ErrDatabaseClosed
	}

	raw, err := json.Marshal(status)
	if err != nil {
		return fmt.Errorf("encode kms rewrap state: %w", err)
	}
	if err := db.Put([]byte(rewrapStateKey), raw); err != nil {
		return fmt.Errorf("save kms rewrap state: %w", err)
	}
	return nil
}
