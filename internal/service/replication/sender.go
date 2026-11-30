package replication

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
)

const maxParts = 10000

var (
	multipartThreshold int64 = 64 << 20
	minPartSize        int64 = 16 << 20
)

var (
	errSSECSkipped = errors.New("objects encrypted with a customer key (SSE-C) cannot be replicated")
	errTargetDown  = errors.New("replication target does not answer")
)

// failureRecorder stores a failed send of a change on the source.
type failureRecorder func(cause error) error

func (st *stream) Deliver(ctx context.Context, rec events.Record) error {
	started := time.Now()
	err := st.deliver(ctx, rec)

	var recorded *recordedFailure
	switch {
	case err == nil || errors.Is(err, events.ErrSkip):
		st.retries.settled(rec.Sequence)
	case errors.As(err, &recorded) && st.giveUp(ctx, rec.Sequence, started):
		log.Warn().Err(err).Str("consumer", st.name).Str("key", rec.Key).Str("version", rec.VersionID).Msg("replication target keeps failing this change, left for the heal pass")
		return events.ErrSkip
	}
	return err
}

func (st *stream) deliver(ctx context.Context, rec events.Record) error {
	if rec.Bucket != st.bucket || rec.VersionID == "" {
		return events.ErrSkip
	}

	cfg, err := bucket.GetReplication(st.bucket)
	if errors.Is(err, bucket.ErrReplicationNotFound) {
		return events.ErrSkip
	}
	if err != nil {
		return err
	}

	if err := st.connect(ctx); err != nil {
		return err
	}

	switch rec.Name {
	case events.ObjectRemovedDelete, events.LifecycleExpirationDelete:
		return st.replicateVersionDelete(ctx, cfg, rec.Key, rec.VersionID)
	default:
		return st.replicateVersion(ctx, cfg, rec.Key, rec.VersionID)
	}
}

func (st *stream) replicateVersion(ctx context.Context, cfg bucket.ReplicationConfiguration, key, versionID string) error {
	m, err := object.GetVersionMetadata(st.bucket, key, versionID)
	if errors.Is(err, storage.ErrVersionNotFound) || errors.Is(err, storage.ErrMetadataNotFound) {
		return events.ErrSkip
	}
	if err != nil {
		return fmt.Errorf("load %s/%s@%s: %w", st.bucket, key, versionID, err)
	}

	if m.ReplicationStatus == object.ReplicationReplica || targetStatus(m, st.target.ARN()) == object.ReplicationCompleted {
		return events.ErrSkip
	}

	rule, ok := cfg.RuleForVersion(st.target.ARN(), m)
	if !ok {
		return events.ErrSkip
	}
	return st.send(ctx, rule, m)
}

func targetStatus(m *storage.Metadatas, target string) string {
	for _, s := range m.ReplicationStates {
		if s.Target == target {
			return s.Status
		}
	}
	return ""
}

// send delivers a version from the event stream. A transient failure only marks it FAILED: the
// consumer keeps retrying it, and those retries must not push back the heal pass.
func (st *stream) send(ctx context.Context, rule bucket.ReplicationRule, m *storage.Metadatas) error {
	return st.transfer(ctx, rule, m, func(cause error) error {
		if isPermanent(cause) {
			return st.countFailure(m)
		}
		return st.markFailed(m)
	})
}

// healSend resends a version from the heal pass. The attempt counts toward its retry delay only
// when the target answers: a version must not be pushed back by an outage.
func (st *stream) healSend(ctx context.Context, rule bucket.ReplicationRule, m *storage.Metadatas) error {
	targetDown := false
	err := st.transfer(ctx, rule, m, func(cause error) error {
		if isPermanent(cause) || st.targetAnswers(ctx) {
			return st.countFailure(m)
		}
		targetDown = true
		return st.markFailed(m)
	})

	if targetDown && ctx.Err() == nil {
		return fmt.Errorf("%w: %w", errTargetDown, err)
	}
	return err
}

func (st *stream) countFailure(m *storage.Metadatas) error {
	return object.RecordReplicationFailure(st.bucket, m.Key, m.VersionID, st.target.ARN(), st.svc.healRetryAt)
}

func (st *stream) markFailed(m *storage.Metadatas) error {
	return object.MarkReplicationFailed(st.bucket, m.Key, m.VersionID, st.target.ARN())
}

func (st *stream) transfer(ctx context.Context, rule bucket.ReplicationRule, m *storage.Metadatas, record failureRecorder) error {
	if m.SSEAlgorithm == object.SSEAlgoC {
		st.counters.skippedSSEC.Add(1)
		st.recordError(fmt.Errorf("%s@%s: %w", m.Key, m.VersionID, errSSECSkipped))
		if err := st.markStatus(m, object.ReplicationFailed); err != nil {
			return err
		}
		return events.ErrSkip
	}

	var err error
	if m.IsDeleteMarker {
		_, err = st.conn().deleteObject(ctx, m.Key, "", replicaHeaders(m))
	} else {
		err = st.putVersion(ctx, rule, m)
	}

	if err != nil {
		return st.sendFailed(ctx, m, err, record)
	}

	st.counters.completed.Add(1)
	st.retries.succeeded(time.Now())
	return st.markStatus(m, object.ReplicationCompleted)
}

// sendFailed retries transient failures through the consumer backoff and gives up on
// answers that will not change, leaving the version FAILED for the heal pass to retry later.
func (st *stream) sendFailed(ctx context.Context, m *storage.Metadatas, cause error, record failureRecorder) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	st.counters.failed.Add(1)
	st.recordError(fmt.Errorf("%s@%s: %w", m.Key, m.VersionID, cause))
	if err := record(cause); err != nil && !errors.Is(err, object.ErrObjectNotFound) {
		return errors.Join(cause, err)
	}

	if isPermanent(cause) {
		return events.ErrSkip
	}
	return &recordedFailure{cause: cause}
}

func isPermanent(err error) bool {
	status := remoteStatus(err)
	switch status {
	case http.StatusNotImplemented, http.StatusHTTPVersionNotSupported:
		return true
	case http.StatusForbidden, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	}
	return status >= http.StatusBadRequest && status < http.StatusInternalServerError
}

func (st *stream) markStatus(m *storage.Metadatas, status string) error {
	err := object.SetReplicationState(st.bucket, m.Key, m.VersionID, st.target.ARN(), status)
	if errors.Is(err, object.ErrObjectNotFound) {
		return nil
	}
	return err
}

func replicaHeaders(m *storage.Metadatas) http.Header {
	h := http.Header{}
	h.Set(HeaderReplica, "true")
	h.Set(HeaderSourceVersionID, m.VersionID)
	h.Set(HeaderSourceMtime, strconv.FormatInt(m.CreatedAt, 10))
	return h
}

func objectHeaders(rule bucket.ReplicationRule, m *storage.Metadatas) http.Header {
	h := http.Header{}
	setIf := func(name, value string) {
		if value != "" {
			h.Set(name, value)
		}
	}

	setIf("Content-Type", m.ContentType)
	setIf("Content-Encoding", m.ContentEncoding)
	setIf("Content-Disposition", m.ContentDisposition)
	setIf("Content-Language", m.ContentLanguage)
	setIf("Cache-Control", m.CacheControl)
	setIf("Expires", m.Expires)
	setIf("X-Amz-Website-Redirect-Location", m.WebsiteRedirectLocation)
	for k, v := range m.UserMetadata {
		h.Set("X-Amz-Meta-"+k, v)
	}

	if len(m.Tags) > 0 {
		tags := url.Values{}
		for _, t := range m.Tags {
			tags.Add(t.Key, t.Value)
		}
		h.Set("X-Amz-Tagging", tags.Encode())
	}

	switch {
	case m.SSEAlgorithm == object.SSEAlgoKMS && rule.KMSEncrypted:
		h.Set("X-Amz-Server-Side-Encryption", object.SSEAlgoKMS)
		setIf("X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id", m.SSEKeyID)
	case m.SSEAlgorithm == object.SSEAlgoS3 || m.SSEAlgorithm == object.SSEAlgoKMS:
		h.Set("X-Amz-Server-Side-Encryption", object.SSEAlgoS3)
	}
	return h
}

func (st *stream) putVersion(ctx context.Context, rule bucket.ReplicationRule, m *storage.Metadatas) error {
	obj, err := object.GetObject(&object.GetObjectRequest{Bucket: st.bucket, Key: m.Key, VersionID: m.VersionID})
	if err != nil {
		return fmt.Errorf("open %s/%s@%s: %w", st.bucket, m.Key, m.VersionID, err)
	}
	if closer, ok := obj.Reader.(io.Closer); ok {
		defer closer.Close()
	}

	headers := objectHeaders(rule, m)
	if m.Size > multipartThreshold {
		return st.putMultipart(ctx, m, obj.Reader, headers)
	}

	for name, values := range replicaHeaders(m) {
		headers[name] = values
	}
	if _, err := st.conn().putObject(ctx, m.Key, obj.Reader, m.Size, headers); err != nil {
		return err
	}
	st.counters.bytesSent.Add(uint64(m.Size))
	return nil
}

func partSize(size int64) int64 {
	return max(minPartSize, (size+maxParts-1)/maxParts)
}

func (st *stream) putMultipart(ctx context.Context, m *storage.Metadatas, body io.Reader, headers http.Header) error {
	uploadID, err := st.conn().createMultipart(ctx, m.Key, headers)
	if err != nil {
		return err
	}

	parts, err := st.uploadParts(ctx, m, uploadID, body)
	if err == nil {
		_, err = st.conn().completeMultipart(ctx, m.Key, uploadID, parts, replicaHeaders(m))
	}
	if err != nil {
		abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), targetCheckTimeout)
		defer cancel()
		return errors.Join(err, st.conn().abortMultipart(abortCtx, m.Key, uploadID))
	}
	return nil
}

func (st *stream) uploadParts(ctx context.Context, m *storage.Metadatas, uploadID string, body io.Reader) ([]completedPartXML, error) {
	size := partSize(m.Size)

	var parts []completedPartXML
	for offset, number := int64(0), 1; offset < m.Size; offset, number = offset+size, number+1 {
		length := min(size, m.Size-offset)
		etag, err := st.conn().uploadPart(ctx, m.Key, uploadID, number, io.LimitReader(body, length), length, nil)
		if err != nil {
			return nil, fmt.Errorf("part %d of %s: %w", number, m.Key, err)
		}
		st.counters.bytesSent.Add(uint64(length))
		parts = append(parts, completedPartXML{PartNumber: number, ETag: etag})
	}
	return parts, nil
}
