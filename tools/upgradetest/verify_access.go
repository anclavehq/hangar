package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/anclavehq/hangar/tools/upgradetest/harness"
)

const (
	probeKey     = "authprobe/object.bin"
	readProbeKey = "sizes/4k"
)

func isDenied(status int) bool {
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

func (e *Env) checkObjectLock() []error {
	var errs []error
	for _, name := range []string{bucketCompliance, bucketGovernance} {
		b := e.model.bucket(name)
		for key, versions := range b.Keys {
			for _, v := range versions {
				if v.DeleteMarker {
					continue
				}
				errs = append(errs, e.checkLockedVersion(name, key, v)...)
			}
		}
	}
	return errs
}

func (e *Env) checkLockedVersion(bucket, key string, v Version) []error {
	where := fmt.Sprintf("%s/%s@%s", bucket, key, v.ID)
	var errs []error

	_, err := e.s3.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), VersionId: aws.String(v.ID)})
	if err == nil {
		errs = append(errs, fmt.Errorf("%s: locked version was deleted", where))
		e.model.bucket(bucket).removeVersion(key, v.ID)
		return errs
	}
	if !isDenied(harness.HTTPStatus(err)) {
		errs = append(errs, fmt.Errorf("%s: delete of locked version failed with unexpected error %v", where, err))
	}

	if bucket != bucketCompliance {
		return errs
	}

	_, err = e.s3.PutObjectRetention(e.ctx, &s3.PutObjectRetentionInput{
		Bucket:    aws.String(bucket),
		Key:       aws.String(key),
		VersionId: aws.String(v.ID),
		Retention: &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeCompliance, RetainUntilDate: aws.Time(time.Now().Add(time.Hour))},
	})
	if err == nil {
		errs = append(errs, fmt.Errorf("%s: compliance retention was shortened", where))
	}
	return errs
}

func (b *BucketModel) removeVersion(key, versionID string) {
	versions := b.Keys[key]
	for i, v := range versions {
		if v.ID == versionID {
			b.Keys[key] = append(versions[:i:i], versions[i+1:]...)
			break
		}
	}
	if len(b.Keys[key]) == 0 {
		delete(b.Keys, key)
	}
}

func (e *Env) lockSnapshot() map[string]string {
	snap := map[string]string{}
	for _, name := range []string{bucketCompliance, bucketGovernance} {
		for key, versions := range e.model.bucket(name).Keys {
			for _, v := range versions {
				if v.DeleteMarker {
					continue
				}
				id := fmt.Sprintf("lock %s/%s@%s", name, key, v.ID)

				ret, err := e.s3.GetObjectRetention(e.ctx, &s3.GetObjectRetentionInput{Bucket: aws.String(name), Key: aws.String(key), VersionId: aws.String(v.ID)})
				if err != nil {
					snap[id+" retention"] = "error " + fmt.Sprint(harness.HTTPStatus(err))
				} else if ret.Retention != nil {
					snap[id+" retention"] = fmt.Sprintf("%s until %s", ret.Retention.Mode, aws.ToTime(ret.Retention.RetainUntilDate).UTC().Format(time.RFC3339))
				}

				hold, err := e.s3.GetObjectLegalHold(e.ctx, &s3.GetObjectLegalHoldInput{Bucket: aws.String(name), Key: aws.String(key), VersionId: aws.String(v.ID)})
				if err != nil {
					snap[id+" legal-hold"] = "error " + fmt.Sprint(harness.HTTPStatus(err))
				} else if hold.LegalHold != nil {
					snap[id+" legal-hold"] = string(hold.LegalHold.Status)
				}
			}
		}
	}
	return snap
}

func (e *Env) encryptionSnapshot() map[string]string {
	snap := map[string]string{}
	for _, name := range []string{bucketSSE, bucketConfigured} {
		b := e.model.bucket(name)
		for _, key := range b.currentKeys() {
			state := b.current(key)
			in := &s3.HeadObjectInput{Bucket: aws.String(name), Key: aws.String(key)}
			if state.Spec.SSE == sseCustomer {
				in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = ssecHeaders(state.Spec.SSECKey)
			}

			id := fmt.Sprintf("sse %s/%s", name, key)
			head, err := e.s3.HeadObject(e.ctx, in)
			if err != nil {
				snap[id] = "error " + fmt.Sprint(harness.HTTPStatus(err))
				continue
			}
			snap[id] = fmt.Sprintf("sse=%s customer=%s", head.ServerSideEncryption, aws.ToString(head.SSECustomerAlgorithm))
		}
	}
	return snap
}

func (e *Env) checkSSECustomerKeyRequired() []error {
	var errs []error
	b := e.model.bucket(bucketSSE)
	for _, key := range b.currentKeys() {
		state := b.current(key)
		if state.Spec.SSE != sseCustomer {
			continue
		}
		where := bucketSSE + "/" + key

		if _, err := e.s3.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String(bucketSSE), Key: aws.String(key)}); err == nil {
			errs = append(errs, fmt.Errorf("%s: readable without the SSE-C key", where))
		}

		wrong := append([]byte(nil), state.Spec.SSECKey...)
		wrong[0] ^= 0xff
		in := &s3.GetObjectInput{Bucket: aws.String(bucketSSE), Key: aws.String(key)}
		in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = ssecHeaders(wrong)
		if _, err := e.s3.GetObject(e.ctx, in); err == nil {
			errs = append(errs, fmt.Errorf("%s: readable with a wrong SSE-C key", where))
		}
	}
	return errs
}

func (e *Env) checkHTTPTokens() []error {
	var errs []error
	readPath := httpObjectPath(bucketPlain, readProbeKey)
	probePath := httpObjectPath(bucketPlain, probeKey)

	for _, grant := range e.model.Tokens {
		if grant.Bucket != bucketPlain {
			continue
		}
		perms := strings.Join(grant.Permissions, "+")
		canRead := hasAll(grant.Permissions, "read")
		canWrite := hasAll(grant.Permissions, "write")

		resp, _, err := e.httpDo(http.MethodGet, readPath, grant.Token, nil)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("token %s read: %w", perms, err))
		case canRead && resp.StatusCode != http.StatusOK:
			errs = append(errs, fmt.Errorf("token %s read: status %d want 200", perms, resp.StatusCode))
		case !canRead && !isDenied(resp.StatusCode):
			errs = append(errs, fmt.Errorf("token %s read: status %d want 401/403", perms, resp.StatusCode))
		}

		resp, _, err = e.httpDo(http.MethodPut, probePath, grant.Token, []byte("probe"))
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("token %s write: %w", perms, err))
		case canWrite && resp.StatusCode != http.StatusOK:
			errs = append(errs, fmt.Errorf("token %s write: status %d want 200", perms, resp.StatusCode))
		case !canWrite && !isDenied(resp.StatusCode):
			errs = append(errs, fmt.Errorf("token %s write: status %d want 401/403", perms, resp.StatusCode))
		}
	}

	if _, err := e.s3.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucketPlain), Key: aws.String(probeKey)}); err != nil {
		errs = append(errs, fmt.Errorf("remove token probe object: %w", err))
	}

	resp, _, err := e.httpDo(http.MethodGet, readPath, "not-a-valid-token", nil)
	if err != nil || !isDenied(resp.StatusCode) {
		errs = append(errs, fmt.Errorf("invalid token was not rejected: %v %v", statusOf(resp), err))
	}

	public := e.model.bucket(bucketPublic)
	for _, key := range public.currentKeys() {
		resp, body, err := e.httpDo(http.MethodGet, httpObjectPath(bucketPublic, key), "", nil)
		if err != nil || resp.StatusCode != http.StatusOK || harness.SHA256Hex(body) != public.current(key).SHA256 {
			errs = append(errs, fmt.Errorf("anonymous read of public %s failed: %v %v", key, statusOf(resp), err))
		}
	}

	resp, _, err = e.httpDo(http.MethodGet, readPath, "", nil)
	if err != nil || !isDenied(resp.StatusCode) {
		errs = append(errs, fmt.Errorf("anonymous read of private bucket was not rejected: %v %v", statusOf(resp), err))
	}
	return errs
}

func statusOf(resp *http.Response) string {
	if resp == nil {
		return "no response"
	}
	return resp.Status
}

func (e *Env) checkS3Keys() []error {
	if len(e.model.S3Keys) < 3 {
		return []error{fmt.Errorf("model holds %d s3 keys, want 3", len(e.model.S3Keys))}
	}

	readOnly := harness.NewS3Client(e.s3URL, e.model.S3Keys[1], 1)
	scratchWriter := harness.NewS3Client(e.s3URL, e.model.S3Keys[2], 1)

	type probe struct {
		name    string
		allowed bool
		run     func() error
	}
	get := func(cli *s3.Client, bucket, key string) func() error {
		return func() error {
			out, err := cli.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
			if err == nil {
				_ = out.Body.Close()
			}
			return err
		}
	}
	put := func(cli *s3.Client, bucket string) func() error {
		return func() error {
			_, err := cli.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(probeKey), Body: strings.NewReader("probe")})
			return err
		}
	}

	probes := []probe{
		{"read-only key reads plain", true, get(readOnly, bucketPlain, readProbeKey)},
		{"read-only key writes plain", false, put(readOnly, bucketPlain)},
		{"read-only key reads versioned", false, get(readOnly, bucketVersioned, "doc.txt")},
		{"scratch key writes scratch", true, put(scratchWriter, bucketScratch)},
		{"scratch key reads scratch", true, get(scratchWriter, bucketScratch, probeKey)},
		{"scratch key reads plain", false, get(scratchWriter, bucketPlain, readProbeKey)},
		{"scratch key writes plain", false, put(scratchWriter, bucketPlain)},
	}

	var errs []error
	for _, p := range probes {
		err := p.run()
		switch {
		case p.allowed && err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", p.name, err))
		case !p.allowed && err == nil:
			errs = append(errs, fmt.Errorf("%s: allowed, want denied", p.name))
		case !p.allowed && !isDenied(harness.HTTPStatus(err)):
			errs = append(errs, fmt.Errorf("%s: unexpected error %v", p.name, err))
		}
	}

	_, _ = e.s3.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucketPlain), Key: aws.String(probeKey)})

	var listed struct {
		Keys []harness.S3Key `json:"keys"`
	}
	if err := e.admin.Do(http.MethodGet, "/admin/s3keys", nil, &listed); err != nil {
		return append(errs, fmt.Errorf("list s3 keys: %w", err))
	}

	byID := map[string]harness.S3Key{}
	for _, k := range listed.Keys {
		byID[k.AccessKeyID] = k
	}
	for _, want := range e.model.S3Keys {
		got, ok := byID[want.AccessKeyID]
		if !ok {
			errs = append(errs, fmt.Errorf("s3 key %s missing from admin listing", want.AccessKeyID))
			continue
		}
		if fmt.Sprint(sortedCopy(got.Permissions), sortedCopy(got.Buckets)) != fmt.Sprint(sortedCopy(want.Permissions), sortedCopy(want.Buckets)) {
			errs = append(errs, fmt.Errorf("s3 key %s: perms %v buckets %v want %v %v", want.AccessKeyID, got.Permissions, got.Buckets, want.Permissions, want.Buckets))
		}
	}
	return errs
}

func sortedCopy(items []string) []string {
	out := append([]string{}, items...)
	sort.Strings(out)
	return out
}

func marshalConfig(v any, err error) string {
	if err != nil {
		return fmt.Sprintf("error %d", harness.HTTPStatus(err))
	}
	raw, mErr := json.Marshal(v)
	if mErr != nil {
		return "marshal error " + mErr.Error()
	}
	return string(raw)
}

func (e *Env) bucketConfigSnapshot() map[string]string {
	ctx := e.ctx
	cfg := aws.String(bucketConfigured)
	snap := map[string]string{}

	lifecycle, err := e.s3.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: cfg})
	snap["lifecycle"] = marshalConfig(lifecycleRules(lifecycle), err)

	cors, err := e.s3.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: cfg})
	snap["cors"] = marshalConfig(corsRules(cors), err)

	tagging, err := e.s3.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: cfg})
	snap["tagging"] = marshalConfig(tagSet(tagging), err)

	website, err := e.s3.GetBucketWebsite(ctx, &s3.GetBucketWebsiteInput{Bucket: cfg})
	snap["website"] = marshalConfig(websiteDocs(website), err)

	encryption, err := e.s3.GetBucketEncryption(ctx, &s3.GetBucketEncryptionInput{Bucket: cfg})
	snap["encryption"] = marshalConfig(encryptionRules(encryption), err)

	for _, name := range e.model.sortedBucketNames() {
		v, err := e.s3.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(name)})
		if err == nil {
			snap["versioning "+name] = string(v.Status)
		} else {
			snap["versioning "+name] = marshalConfig(nil, err)
		}

		var info map[string]any
		if err := e.admin.Do(http.MethodGet, "/admin/buckets/"+name, nil, &info); err != nil {
			snap["admin "+name] = "error " + err.Error()
		} else {
			snap["admin "+name] = fmt.Sprintf("public=%v max_bytes=%v max_objects=%v", info["public"], info["max_bytes"], info["max_objects"])
		}
	}

	for _, name := range []string{bucketCompliance, bucketGovernance} {
		lock, err := e.s3.GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: aws.String(name)})
		var conf any
		if err == nil {
			conf = lock.ObjectLockConfiguration
		}
		snap["object-lock "+name] = marshalConfig(conf, err)
	}
	return snap
}

type lifecycleRuleSnapshot struct {
	ID             string
	Status         string
	Prefix         string
	ExpirationDays int32
}

func lifecycleRules(out *s3.GetBucketLifecycleConfigurationOutput) any {
	if out == nil {
		return nil
	}

	rules := make([]lifecycleRuleSnapshot, 0, len(out.Rules))
	for _, r := range out.Rules {
		snap := lifecycleRuleSnapshot{ID: aws.ToString(r.ID), Status: string(r.Status), Prefix: aws.ToString(r.Prefix)}
		if r.Filter != nil && r.Filter.Prefix != nil {
			snap.Prefix = aws.ToString(r.Filter.Prefix)
		}
		if r.Expiration != nil {
			snap.ExpirationDays = aws.ToInt32(r.Expiration.Days)
		}
		rules = append(rules, snap)
	}
	return rules
}

func corsRules(out *s3.GetBucketCorsOutput) any {
	if out == nil {
		return nil
	}
	return out.CORSRules
}

func tagSet(out *s3.GetBucketTaggingOutput) any {
	if out == nil {
		return nil
	}
	return out.TagSet
}

func websiteDocs(out *s3.GetBucketWebsiteOutput) any {
	if out == nil {
		return nil
	}
	return []any{out.IndexDocument, out.ErrorDocument}
}

func encryptionRules(out *s3.GetBucketEncryptionOutput) any {
	if out == nil || out.ServerSideEncryptionConfiguration == nil {
		return nil
	}
	return out.ServerSideEncryptionConfiguration.Rules
}

func compareSnapshot(name string, got, want map[string]string) []error {
	var errs []error
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		if got[k] != want[k] {
			errs = append(errs, fmt.Errorf("%s %s: got %s want %s", name, k, got[k], want[k]))
		}
	}
	return errs
}

func (e *Env) completePendingUploads() []error {
	var errs []error
	remaining := e.model.Pending[:0]

	for _, p := range e.model.Pending {
		where := fmt.Sprintf("%s/%s upload %s", p.Bucket, p.Key, p.UploadID)
		if err := e.completePending(p); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
			remaining = append(remaining, p)
		}
	}

	e.model.Pending = remaining
	return errs
}

func (e *Env) completePending(p PendingUpload) error {
	uploads, err := e.s3.ListMultipartUploads(e.ctx, &s3.ListMultipartUploadsInput{Bucket: aws.String(p.Bucket)})
	if err != nil {
		return fmt.Errorf("list uploads: %w", err)
	}
	found := false
	for _, u := range uploads.Uploads {
		if aws.ToString(u.UploadId) == p.UploadID && aws.ToString(u.Key) == p.Key {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("upload missing from ListMultipartUploads")
	}

	parts, err := e.s3.ListParts(e.ctx, &s3.ListPartsInput{Bucket: aws.String(p.Bucket), Key: aws.String(p.Key), UploadId: aws.String(p.UploadID)})
	if err != nil {
		return fmt.Errorf("list parts: %w", err)
	}
	if len(parts.Parts) != len(p.UploadedParts) {
		return fmt.Errorf("listed %d parts want %d", len(parts.Parts), len(p.UploadedParts))
	}
	for i, part := range parts.Parts {
		if aws.ToString(part.ETag) != p.UploadedParts[i] {
			return fmt.Errorf("part %d etag %s want %s", i+1, aws.ToString(part.ETag), p.UploadedParts[i])
		}
	}

	body := p.Spec.Content.Bytes()
	etags := append([]string{}, p.UploadedParts...)
	for n := len(etags) + 1; n <= len(p.Spec.PartSizes); n++ {
		etag, err := e.uploadPart(p.Bucket, p.Key, p.UploadID, p.Spec, body, n)
		if err != nil {
			return err
		}
		etags = append(etags, etag)
	}

	etag, versionID, err := e.completeMultipart(p.Bucket, p.Key, p.UploadID, etags)
	if err != nil {
		return err
	}

	e.model.bucket(p.Bucket).recordPut(p.Key, versionID, &ObjectState{Spec: p.Spec, SHA256: harness.SHA256Hex(body), ETag: etag})
	return nil
}

func (e *Env) checkNativeAPIGone() []error {
	var errs []error

	for _, grant := range e.model.Tokens {
		for _, probe := range []struct {
			method string
			path   string
			body   []byte
		}{
			{method: http.MethodGet, path: "/" + grant.Bucket},
			{method: http.MethodGet, path: httpObjectPath(bucketPlain, readProbeKey)},
			{method: http.MethodPut, path: httpObjectPath(bucketPlain, probeKey), body: []byte("probe")},
		} {
			resp, _, err := e.httpDo(probe.method, probe.path, grant.Token, probe.body)
			if err != nil || resp.StatusCode != http.StatusNotFound {
				errs = append(errs, fmt.Errorf("legacy token on %s %s answered %v %v, want 404", probe.method, probe.path, statusOf(resp), err))
			}
		}
	}

	if len(e.model.Tokens) > 0 {
		resp, _, err := e.httpDo(http.MethodGet, "/admin/buckets", e.model.Tokens[0].Token, nil)
		if err != nil || resp.StatusCode != http.StatusUnauthorized {
			errs = append(errs, fmt.Errorf("legacy token on the admin API answered %v %v, want 401", statusOf(resp), err))
		}
	}

	if _, err := e.s3.HeadObject(e.ctx, &s3.HeadObjectInput{Bucket: aws.String(bucketPlain), Key: aws.String(probeKey)}); harness.HTTPStatus(err) != http.StatusNotFound {
		errs = append(errs, fmt.Errorf("a native write probe reached the store: %v", err))
	}
	return errs
}

func (e *Env) checkPublicAnonymousS3() []error {
	var errs []error

	public := e.model.bucket(bucketPublic)
	for _, key := range public.currentKeys() {
		resp, body, err := e.anonymousS3Get(httpObjectPath(bucketPublic, key))
		if err != nil || resp.StatusCode != http.StatusOK || harness.SHA256Hex(body) != public.current(key).SHA256 {
			errs = append(errs, fmt.Errorf("anonymous S3 read of public %s failed: %v %v", key, statusOf(resp), err))
		}
	}

	resp, _, err := e.anonymousS3Get(httpObjectPath(bucketPlain, readProbeKey))
	if err != nil || !isDenied(resp.StatusCode) {
		errs = append(errs, fmt.Errorf("anonymous S3 read of a private bucket was not rejected: %v %v", statusOf(resp), err))
	}

	resp, _, err = e.httpDo(http.MethodGet, httpObjectPath(bucketPublic, public.currentKeys()[0]), "", nil)
	if err != nil || resp.StatusCode != http.StatusNotFound {
		errs = append(errs, fmt.Errorf("anonymous read on the admin listener answered %v %v, want 404", statusOf(resp), err))
	}
	return errs
}

func (e *Env) anonymousS3Get(path string) (*http.Response, []byte, error) {
	resp, err := e.httpCli.Get(e.s3URL + path)
	if err != nil {
		return nil, nil, fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read GET %s: %w", path, err)
	}
	return resp, body, nil
}

func (e *Env) checkAdminAPI() []error {
	var errs []error

	var listed struct {
		Buckets []struct {
			Name string `json:"name"`
		} `json:"buckets"`
	}
	if err := e.admin.Do(http.MethodGet, "/admin/buckets", nil, &listed); err != nil {
		errs = append(errs, err)
	}
	got := make([]string, 0, len(listed.Buckets))
	for _, b := range listed.Buckets {
		got = append(got, b.Name)
	}
	sort.Strings(got)
	if diff := diffLists(got, e.model.sortedBucketNames()); diff != "" {
		errs = append(errs, fmt.Errorf("admin bucket list: %s", diff))
	}

	var detailed map[string]any
	if err := e.admin.Do(http.MethodGet, "/status", nil, &detailed); err != nil {
		errs = append(errs, err)
	}
	if detailed["status"] != "ok" || detailed["checks"] == nil || detailed["version"] == nil {
		errs = append(errs, fmt.Errorf("admin /status answered %v, want ok with checks and version", detailed))
	}

	resp, raw, err := e.httpDo(http.MethodGet, "/status", "", nil)
	var anonymous map[string]any
	if err == nil {
		err = json.Unmarshal(raw, &anonymous)
	}
	if err != nil || resp.StatusCode != http.StatusOK || len(anonymous) != 2 || anonymous["status"] != "ok" {
		errs = append(errs, fmt.Errorf("anonymous /status answered %v %s %v, want only status and version", statusOf(resp), raw, err))
	}
	return errs
}
