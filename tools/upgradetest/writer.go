package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/anclavehq/hangar/tools/upgradetest/harness"
)

type Env struct {
	ctx      context.Context
	s3       *s3.Client
	admin    *harness.Admin
	apiURL   string
	s3URL    string
	model    *Model
	legacy   bool
	httpCli  *http.Client
	rwTokens map[string]string
}

func newEnv(ctx context.Context, cfg harness.ServerConfig, model *Model, legacy bool) *Env {
	env := &Env{
		ctx:      ctx,
		admin:    harness.NewAdmin(cfg.APIURL(), cfg.AdminToken),
		apiURL:   cfg.APIURL(),
		s3URL:    cfg.S3URL(),
		model:    model,
		legacy:   legacy,
		httpCli:  &http.Client{Timeout: 5 * time.Minute},
		rwTokens: map[string]string{},
	}

	for _, t := range model.Tokens {
		if hasAll(t.Permissions, "read", "write", "delete") {
			env.rwTokens[t.Bucket] = t.Token
		}
	}
	if len(model.S3Keys) > 0 {
		env.s3 = harness.NewS3Client(env.s3URL, model.S3Keys[0], 3)
	}
	return env
}

func hasAll(have []string, want ...string) bool {
	for _, w := range want {
		found := false
		for _, h := range have {
			if h == w {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func ssecHeaders(key []byte) (algorithm, keyB64, keyMD5 *string) {
	sum := md5.Sum(key)
	return aws.String("AES256"), aws.String(base64.StdEncoding.EncodeToString(key)), aws.String(base64.StdEncoding.EncodeToString(sum[:]))
}

func tagQuery(tags map[string]string) *string {
	if len(tags) == 0 {
		return nil
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	values := url.Values{}
	for _, k := range keys {
		values.Set(k, tags[k])
	}
	return aws.String(values.Encode())
}

func (e *Env) put(bucket, key string, spec ObjectSpec) (*ObjectState, error) {
	body := spec.Content.Bytes()
	state := &ObjectState{Spec: spec, SHA256: harness.SHA256Hex(body), Legacy: e.legacy}

	var (
		etag, versionID string
		err             error
	)
	switch {
	case spec.ViaHTTPAPI && !e.legacy:
		return nil, fmt.Errorf("put %s/%s: the native HTTP API only exists on the legacy binary", bucket, key)
	case spec.ViaHTTPAPI:
		etag, versionID, state.ObjectHash, err = e.putHTTP(bucket, httpUploadPath(bucket, key, spec), body)
	case len(spec.PartSizes) > 0:
		etag, versionID, err = e.putMultipart(bucket, key, spec, body)
	default:
		etag, versionID, err = e.putSingle(bucket, key, spec, body)
	}
	if err != nil {
		return nil, fmt.Errorf("put %s/%s: %w", bucket, key, err)
	}

	state.ETag = etag
	if e.legacy {
		key, state.Spec = legacyRetained(key, state.Spec)
	}
	e.model.bucket(bucket).recordPut(key, versionID, state)
	return state, nil
}

func legacyRetained(key string, spec ObjectSpec) (string, ObjectSpec) {
	spec.Metadata = nil
	spec.CacheControl = ""
	if len(spec.PartSizes) > 0 {
		spec.Tags = nil
	}
	return strings.TrimSuffix(key, "/"), spec
}

func (e *Env) putSingle(bucket, key string, spec ObjectSpec, body []byte) (string, string, error) {
	in := &s3.PutObjectInput{
		Bucket:  aws.String(bucket),
		Key:     aws.String(key),
		Body:    bytes.NewReader(body),
		Tagging: tagQuery(spec.Tags),
	}
	applyCommonPut(in, spec)

	out, err := e.s3.PutObject(e.ctx, in)
	if err != nil {
		return "", "", err
	}
	return aws.ToString(out.ETag), aws.ToString(out.VersionId), nil
}

func applyCommonPut(in *s3.PutObjectInput, spec ObjectSpec) {
	if spec.ContentType != "" {
		in.ContentType = aws.String(spec.ContentType)
	}
	if spec.CacheControl != "" {
		in.CacheControl = aws.String(spec.CacheControl)
	}
	in.Metadata = spec.Metadata

	switch spec.SSE {
	case sseS3:
		in.ServerSideEncryption = types.ServerSideEncryptionAes256
	case sseCustomer:
		in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = ssecHeaders(spec.SSECKey)
	}

	if spec.Lock != nil {
		if spec.Lock.Mode != "" {
			in.ObjectLockMode = types.ObjectLockMode(spec.Lock.Mode)
			in.ObjectLockRetainUntilDate = aws.Time(spec.Lock.RetainUntil)
		}
		if spec.Lock.LegalHold {
			in.ObjectLockLegalHoldStatus = types.ObjectLockLegalHoldStatusOn
		}
	}
}

func (e *Env) createMultipart(bucket, key string, spec ObjectSpec) (string, error) {
	in := &s3.CreateMultipartUploadInput{
		Bucket:  aws.String(bucket),
		Key:     aws.String(key),
		Tagging: tagQuery(spec.Tags),
	}
	if spec.ContentType != "" {
		in.ContentType = aws.String(spec.ContentType)
	}
	in.Metadata = spec.Metadata

	switch spec.SSE {
	case sseS3:
		in.ServerSideEncryption = types.ServerSideEncryptionAes256
	case sseCustomer:
		in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = ssecHeaders(spec.SSECKey)
	}

	out, err := e.s3.CreateMultipartUpload(e.ctx, in)
	if err != nil {
		return "", fmt.Errorf("create multipart: %w", err)
	}
	return aws.ToString(out.UploadId), nil
}

func partBounds(sizes []int64, number int) (int64, int64) {
	var start int64
	for i := 0; i < number-1; i++ {
		start += sizes[i]
	}
	return start, start + sizes[number-1]
}

func (e *Env) uploadPart(bucket, key, uploadID string, spec ObjectSpec, body []byte, number int) (string, error) {
	start, end := partBounds(spec.PartSizes, number)
	in := &s3.UploadPartInput{
		Bucket:     aws.String(bucket),
		Key:        aws.String(key),
		UploadId:   aws.String(uploadID),
		PartNumber: aws.Int32(int32(number)),
		Body:       bytes.NewReader(body[start:end]),
	}
	if spec.SSE == sseCustomer {
		in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = ssecHeaders(spec.SSECKey)
	}

	out, err := e.s3.UploadPart(e.ctx, in)
	if err != nil {
		return "", fmt.Errorf("upload part %d: %w", number, err)
	}
	return aws.ToString(out.ETag), nil
}

func (e *Env) completeMultipart(bucket, key, uploadID string, etags []string) (string, string, error) {
	parts := make([]types.CompletedPart, len(etags))
	for i, etag := range etags {
		parts[i] = types.CompletedPart{ETag: aws.String(etag), PartNumber: aws.Int32(int32(i + 1))}
	}

	out, err := e.s3.CompleteMultipartUpload(e.ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(bucket),
		Key:             aws.String(key),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	if err != nil {
		return "", "", fmt.Errorf("complete multipart: %w", err)
	}
	return aws.ToString(out.ETag), aws.ToString(out.VersionId), nil
}

func (e *Env) putMultipart(bucket, key string, spec ObjectSpec, body []byte) (string, string, error) {
	uploadID, err := e.createMultipart(bucket, key, spec)
	if err != nil {
		return "", "", err
	}

	etags := make([]string, len(spec.PartSizes))
	for i := range spec.PartSizes {
		if etags[i], err = e.uploadPart(bucket, key, uploadID, spec, body, i+1); err != nil {
			return "", "", err
		}
	}
	return e.completeMultipart(bucket, key, uploadID, etags)
}

func (e *Env) startPending(bucket, key string, spec ObjectSpec, uploadedParts int) error {
	body := spec.Content.Bytes()
	uploadID, err := e.createMultipart(bucket, key, spec)
	if err != nil {
		return fmt.Errorf("pending %s/%s: %w", bucket, key, err)
	}

	pending := PendingUpload{Bucket: bucket, Key: key, UploadID: uploadID, Spec: spec}
	if e.legacy {
		_, pending.Spec = legacyRetained(key, spec)
	}
	for n := 1; n <= uploadedParts; n++ {
		etag, err := e.uploadPart(bucket, key, uploadID, spec, body, n)
		if err != nil {
			return fmt.Errorf("pending %s/%s: %w", bucket, key, err)
		}
		pending.UploadedParts = append(pending.UploadedParts, etag)
	}
	e.model.Pending = append(e.model.Pending, pending)
	return nil
}

func (e *Env) delete(bucket, key string) error {
	out, err := e.s3.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return fmt.Errorf("delete %s/%s: %w", bucket, key, err)
	}
	e.model.bucket(bucket).recordDelete(key, aws.ToString(out.VersionId))
	return nil
}

func (e *Env) deleteVersion(bucket, key, versionID string) error {
	_, err := e.s3.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), VersionId: aws.String(versionID)})
	if err != nil {
		return fmt.Errorf("delete version %s of %s/%s: %w", versionID, bucket, key, err)
	}

	e.model.bucket(bucket).removeVersion(key, versionID)
	return nil
}

func httpObjectPath(bucket, key string) string {
	segments := strings.Split(key, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	return "/" + bucket + "/" + strings.Join(segments, "/")
}

func (e *Env) httpDo(method, path, token string, body []byte) (*http.Response, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequest(method, e.apiURL+path, reader)
	if err != nil {
		return nil, nil, fmt.Errorf("build %s %s: %w", method, path, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}

	resp, err := e.httpCli.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s %s: %w", method, path, err)
	}
	return resp, raw, nil
}

func httpUploadPath(bucket, key string, spec ObjectSpec) string {
	if spec.RawHTTPPath {
		return "/" + bucket + "/" + key
	}
	return httpObjectPath(bucket, key)
}

func (e *Env) putHTTP(bucket, path string, body []byte) (string, string, string, error) {
	token := e.rwTokens[bucket]
	if token == "" {
		return "", "", "", fmt.Errorf("no read-write token for bucket %s", bucket)
	}

	resp, raw, err := e.httpDo(http.MethodPut, path, token, body)
	if err != nil {
		return "", "", "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("http upload status %d: %s", resp.StatusCode, raw)
	}

	var out struct {
		ETag       string `json:"etag"`
		ObjectHash string `json:"object_hash"`
		VersionID  string `json:"version_id"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", "", fmt.Errorf("decode http upload response %q: %w", raw, err)
	}
	return out.ETag, out.VersionID, out.ObjectHash, nil
}
