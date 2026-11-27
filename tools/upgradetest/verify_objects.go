package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/sowahq/hangar/tools/upgradetest/harness"
)

const chunkBoundary = 4 * MiB

type byteRange struct {
	start, end int64
}

func rangesFor(size int64) []byteRange {
	if size < 2 {
		return nil
	}

	third := size / 3
	ranges := []byteRange{
		{0, 0},
		{third, min(size-1, third+4095)},
		{size - min(100, size), size - 1},
	}
	if size > chunkBoundary+64 {
		ranges = append(ranges, byteRange{chunkBoundary - 32, chunkBoundary + 31})
	}
	return ranges
}

func (e *Env) getObject(bucket, key, versionID string, spec ObjectSpec, rangeHeader string) (*s3.GetObjectOutput, []byte, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}
	if versionID != "" {
		in.VersionId = aws.String(versionID)
	}
	if rangeHeader != "" {
		in.Range = aws.String(rangeHeader)
	}
	if spec.SSE == sseCustomer {
		in.SSECustomerAlgorithm, in.SSECustomerKey, in.SSECustomerKeyMD5 = ssecHeaders(spec.SSECKey)
	}

	out, err := e.s3.GetObject(e.ctx, in)
	if err != nil {
		return nil, nil, err
	}
	defer out.Body.Close()

	body, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read body: %w", err)
	}
	return out, body, nil
}

func (e *Env) verifyObject(bucket, key, versionID string, state *ObjectState, withRanges bool) []error {
	where := fmt.Sprintf("%s/%s", bucket, key)
	if versionID != "" {
		where += "@" + versionID
	}

	out, body, err := e.getObject(bucket, key, versionID, state.Spec, "")
	if err != nil {
		return []error{fmt.Errorf("%s: get: %w", where, err)}
	}

	var errs []error
	if got := harness.SHA256Hex(body); got != state.SHA256 {
		errs = append(errs, fmt.Errorf("%s: content sha256 %s (len %d) want %s (len %d)", where, got, len(body), state.SHA256, state.Spec.Content.Size))
	}
	if got := aws.ToString(out.ETag); got != state.ETag {
		errs = append(errs, fmt.Errorf("%s: etag %s want %s", where, got, state.ETag))
	}
	if want := state.Spec.ContentType; want != "" && aws.ToString(out.ContentType) != want {
		errs = append(errs, fmt.Errorf("%s: content-type %q want %q", where, aws.ToString(out.ContentType), want))
	}
	if want := state.Spec.CacheControl; want != "" && aws.ToString(out.CacheControl) != want {
		errs = append(errs, fmt.Errorf("%s: cache-control %q want %q", where, aws.ToString(out.CacheControl), want))
	}
	for k, want := range state.Spec.Metadata {
		if got := out.Metadata[k]; got != want {
			errs = append(errs, fmt.Errorf("%s: metadata %s=%q want %q", where, k, got, want))
		}
	}

	if len(state.Spec.Tags) > 0 {
		errs = append(errs, e.verifyTags(bucket, key, versionID, state.Spec.Tags, where)...)
	}

	if !withRanges {
		return errs
	}

	full := state.Spec.Content.Bytes()
	for _, r := range rangesFor(int64(len(full))) {
		header := fmt.Sprintf("bytes=%d-%d", r.start, r.end)
		_, part, err := e.getObject(bucket, key, versionID, state.Spec, header)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: range %s: %w", where, header, err))
			continue
		}
		if !bytes.Equal(part, full[r.start:r.end+1]) {
			errs = append(errs, fmt.Errorf("%s: range %s returned %d wrong bytes", where, header, len(part)))
		}
	}
	return errs
}

func (e *Env) verifyTags(bucket, key, versionID string, want map[string]string, where string) []error {
	in := &s3.GetObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String(key)}
	if versionID != "" {
		in.VersionId = aws.String(versionID)
	}

	out, err := e.s3.GetObjectTagging(e.ctx, in)
	if err != nil {
		return []error{fmt.Errorf("%s: get tagging: %w", where, err)}
	}

	got := map[string]string{}
	for _, t := range out.TagSet {
		got[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		return []error{fmt.Errorf("%s: tags %v want %v", where, got, want)}
	}
	return nil
}

func (e *Env) checkCurrentObjects() []error {
	var errs []error
	for _, name := range e.model.sortedBucketNames() {
		b := e.model.bucket(name)
		for _, key := range b.currentKeys() {
			errs = append(errs, e.verifyObject(name, key, "", b.current(key), true)...)
		}
	}
	return errs
}

func (e *Env) checkVersions() []error {
	var errs []error
	for _, name := range e.model.sortedBucketNames() {
		b := e.model.bucket(name)
		if !b.Versioned {
			continue
		}

		listed, err := e.listAllVersions(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		var want []string
		for key, versions := range b.Keys {
			for i, v := range versions {
				want = append(want, versionLine(key, v.ID, i == len(versions)-1, v.DeleteMarker))
			}
		}
		sort.Strings(want)

		if diff := diffLists(listed, want); diff != "" {
			errs = append(errs, fmt.Errorf("%s: version listing differs: %s", name, diff))
		}

		for key, versions := range b.Keys {
			for _, v := range versions {
				if v.DeleteMarker {
					continue
				}
				errs = append(errs, e.verifyObject(name, key, v.ID, v.Object, false)...)
			}

			if versions[len(versions)-1].DeleteMarker {
				_, err := e.s3.HeadObject(e.ctx, &s3.HeadObjectInput{Bucket: aws.String(name), Key: aws.String(key)})
				if harness.HTTPStatus(err) != http.StatusNotFound {
					errs = append(errs, fmt.Errorf("%s/%s: latest is a delete marker but HEAD returned %v", name, key, err))
				}
			}
		}
	}
	return errs
}

func versionLine(key, id string, latest, marker bool) string {
	return fmt.Sprintf("%s|%s|latest=%t|marker=%t", key, id, latest, marker)
}

func (e *Env) listAllVersions(bucket string) ([]string, error) {
	var (
		lines           []string
		keyMarker       *string
		versionIDMarker *string
	)
	for page := 0; page < 1000; page++ {
		out, err := e.s3.ListObjectVersions(e.ctx, &s3.ListObjectVersionsInput{
			Bucket:          aws.String(bucket),
			MaxKeys:         aws.Int32(3),
			KeyMarker:       keyMarker,
			VersionIdMarker: versionIDMarker,
		})
		if err != nil {
			return nil, fmt.Errorf("%s: list versions: %w", bucket, err)
		}

		for _, v := range out.Versions {
			lines = append(lines, versionLine(aws.ToString(v.Key), aws.ToString(v.VersionId), aws.ToBool(v.IsLatest), false))
		}
		for _, d := range out.DeleteMarkers {
			lines = append(lines, versionLine(aws.ToString(d.Key), aws.ToString(d.VersionId), aws.ToBool(d.IsLatest), true))
		}

		if !aws.ToBool(out.IsTruncated) {
			sort.Strings(lines)
			return lines, nil
		}
		keyMarker, versionIDMarker = out.NextKeyMarker, out.NextVersionIdMarker
	}
	return nil, fmt.Errorf("%s: version listing did not terminate", bucket)
}

func diffLists(got, want []string) string {
	gotSet := map[string]int{}
	for _, g := range got {
		gotSet[g]++
	}

	var missing, extra []string
	for _, w := range want {
		if gotSet[w] > 0 {
			gotSet[w]--
			continue
		}
		missing = append(missing, w)
	}
	for g, n := range gotSet {
		for range n {
			extra = append(extra, g)
		}
	}
	sort.Strings(extra)

	if len(missing) == 0 && len(extra) == 0 {
		if len(got) == len(want) {
			for i := range got {
				if got[i] != want[i] {
					return fmt.Sprintf("order differs at %d: got %q want %q", i, got[i], want[i])
				}
			}
		}
		return ""
	}
	return fmt.Sprintf("missing %q extra %q", truncateList(missing), truncateList(extra))
}

func truncateList(items []string) []string {
	if len(items) > 6 {
		return append(items[:6:6], fmt.Sprintf("...+%d", len(items)-6))
	}
	return items
}

type listing struct {
	keys     []string
	prefixes []string
	sizes    map[string]int64
	etags    map[string]string
}

func expectedListing(keys []string, prefix, delimiter string) listing {
	var out listing
	seen := map[string]bool{}
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := k[len(prefix):]
		if delimiter != "" {
			if idx := strings.Index(rest, delimiter); idx >= 0 {
				cp := prefix + rest[:idx+len(delimiter)]
				if !seen[cp] {
					seen[cp] = true
					out.prefixes = append(out.prefixes, cp)
				}
				continue
			}
		}
		out.keys = append(out.keys, k)
	}
	sort.Strings(out.prefixes)
	return out
}

func (e *Env) listV2(bucket, prefix, delimiter string, maxKeys int32) (listing, error) {
	out := listing{sizes: map[string]int64{}, etags: map[string]string{}}
	var token *string
	for page := 0; page < 10000; page++ {
		in := &s3.ListObjectsV2Input{Bucket: aws.String(bucket), MaxKeys: aws.Int32(maxKeys), ContinuationToken: token}
		if prefix != "" {
			in.Prefix = aws.String(prefix)
		}
		if delimiter != "" {
			in.Delimiter = aws.String(delimiter)
		}

		resp, err := e.s3.ListObjectsV2(e.ctx, in)
		if err != nil {
			return out, fmt.Errorf("list v2 %s prefix=%q: %w", bucket, prefix, err)
		}
		collectListing(&out, resp.Contents, resp.CommonPrefixes)

		if !aws.ToBool(resp.IsTruncated) {
			return out, nil
		}
		token = resp.NextContinuationToken
	}
	return out, fmt.Errorf("list v2 %s did not terminate", bucket)
}

func (e *Env) listV1(bucket, prefix, delimiter string, maxKeys int32) (listing, error) {
	out := listing{sizes: map[string]int64{}, etags: map[string]string{}}
	var marker *string
	for page := 0; page < 10000; page++ {
		in := &s3.ListObjectsInput{Bucket: aws.String(bucket), MaxKeys: aws.Int32(maxKeys), Marker: marker}
		if prefix != "" {
			in.Prefix = aws.String(prefix)
		}
		if delimiter != "" {
			in.Delimiter = aws.String(delimiter)
		}

		resp, err := e.s3.ListObjects(e.ctx, in)
		if err != nil {
			return out, fmt.Errorf("list v1 %s prefix=%q: %w", bucket, prefix, err)
		}
		collectListing(&out, resp.Contents, resp.CommonPrefixes)

		if !aws.ToBool(resp.IsTruncated) {
			return out, nil
		}

		next := aws.ToString(resp.NextMarker)
		if next == "" && len(resp.Contents) > 0 {
			next = aws.ToString(resp.Contents[len(resp.Contents)-1].Key)
		}
		if next == "" && len(resp.CommonPrefixes) > 0 {
			next = aws.ToString(resp.CommonPrefixes[len(resp.CommonPrefixes)-1].Prefix)
		}
		marker = aws.String(next)
	}
	return out, fmt.Errorf("list v1 %s did not terminate", bucket)
}

func collectListing(out *listing, contents []types.Object, prefixes []types.CommonPrefix) {
	for _, o := range contents {
		key := aws.ToString(o.Key)
		out.keys = append(out.keys, key)
		out.sizes[key] = aws.ToInt64(o.Size)
		out.etags[key] = aws.ToString(o.ETag)
	}
	for _, p := range prefixes {
		out.prefixes = append(out.prefixes, aws.ToString(p.Prefix))
	}
}

func (e *Env) checkLists() []error {
	var errs []error
	for _, name := range e.model.sortedBucketNames() {
		if name == bucketScratch {
			continue
		}

		b := e.model.bucket(name)
		keys := b.currentKeys()

		for _, prefix := range listPrefixes {
			for _, delimiter := range []string{"", "/"} {
				want := expectedListing(keys, prefix, delimiter)
				where := fmt.Sprintf("%s prefix=%q delimiter=%q", name, prefix, delimiter)

				v2, err := e.listV2(name, prefix, delimiter, 7)
				if err != nil {
					errs = append(errs, err)
				} else {
					errs = append(errs, compareListing("v2 "+where, v2, want)...)
					errs = append(errs, compareListedAttributes("v2 "+where, v2, b)...)
				}

				v1, err := e.listV1(name, prefix, delimiter, 5)
				if err != nil {
					errs = append(errs, err)
				} else {
					errs = append(errs, compareListing("v1 "+where, v1, want)...)
				}
			}
		}
	}
	return errs
}

func compareListing(where string, got, want listing) []error {
	var errs []error
	if diff := diffLists(got.keys, want.keys); diff != "" {
		errs = append(errs, fmt.Errorf("%s keys: %s", where, diff))
	}
	if diff := diffLists(got.prefixes, want.prefixes); diff != "" {
		errs = append(errs, fmt.Errorf("%s common prefixes: %s", where, diff))
	}
	return errs
}

func compareListedAttributes(where string, got listing, b *BucketModel) []error {
	var errs []error
	for _, key := range got.keys {
		state := b.current(key)
		if state == nil {
			continue
		}
		if got.sizes[key] != state.Spec.Content.Size {
			errs = append(errs, fmt.Errorf("%s %s: listed size %d want %d", where, key, got.sizes[key], state.Spec.Content.Size))
		}
		if got.etags[key] != state.ETag {
			errs = append(errs, fmt.Errorf("%s %s: listed etag %s want %s", where, key, got.etags[key], state.ETag))
		}
	}
	return errs
}

type httpListedObject struct {
	Key        string `json:"key"`
	Size       int64  `json:"size"`
	ObjectHash string `json:"object_hash"`
}

func (e *Env) httpList(bucket string) (map[string]httpListedObject, error) {
	resp, raw, err := e.httpDo(http.MethodGet, "/"+url.PathEscape(bucket), e.rwTokens[bucket], nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http list %s: status %d: %s", bucket, resp.StatusCode, raw)
	}

	var out struct {
		Objects []httpListedObject `json:"objects"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("http list %s: %w", bucket, err)
	}

	byKey := make(map[string]httpListedObject, len(out.Objects))
	for _, o := range out.Objects {
		byKey[o.Key] = o
	}
	return byKey, nil
}

func (e *Env) checkHTTPListAndObjectHash(requireHash bool) []error {
	var errs []error
	hashBySHA := map[string]string{}

	for _, name := range e.model.sortedBucketNames() {
		if name == bucketScratch {
			continue
		}

		listed, err := e.httpList(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		b := e.model.bucket(name)
		keys := b.currentKeys()

		got := make([]string, 0, len(listed))
		for k := range listed {
			got = append(got, k)
		}
		sort.Strings(got)
		if diff := diffLists(got, keys); diff != "" {
			errs = append(errs, fmt.Errorf("http list %s: %s", name, diff))
		}

		for _, key := range keys {
			state := b.current(key)
			obj, ok := listed[key]
			if !ok {
				continue
			}
			errs = append(errs, checkObjectHash(name, key, state, obj.ObjectHash, requireHash, hashBySHA)...)
		}
	}
	return errs
}

func checkObjectHash(bucket, key string, state *ObjectState, listed string, requireHash bool, hashBySHA map[string]string) []error {
	where := bucket + "/" + key
	switch {
	case state.ObjectHash == "" && listed == "":
		if requireHash {
			return []error{fmt.Errorf("%s: object_hash still empty", where)}
		}
		return nil
	case state.ObjectHash == "":
		state.ObjectHash = listed
	case listed != state.ObjectHash:
		return []error{fmt.Errorf("%s: object_hash %q want %q", where, listed, state.ObjectHash)}
	}

	if len(state.Spec.PartSizes) > 0 || state.Spec.SSE != sseNone {
		return nil
	}
	if prior, ok := hashBySHA[state.SHA256]; ok && prior != state.ObjectHash {
		return []error{fmt.Errorf("%s: object_hash %q differs from %q for identical content", where, state.ObjectHash, prior)}
	}
	hashBySHA[state.SHA256] = state.ObjectHash
	return nil
}
