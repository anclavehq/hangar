package object

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	bucketSvc "github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/internal/testutil"
)

func setupSuspendedLockBucket(t *testing.T, name string, defaultRetention *bucketSvc.DefaultRetention) {
	t.Helper()
	enableVersioning(t, name)
	if err := bucketSvc.PutObjectLockConfig(name, &bucketSvc.ObjectLockConfig{Enabled: true, DefaultRetention: defaultRetention}); err != nil {
		t.Fatalf("PutObjectLockConfig: %v", err)
	}
	if err := bucketSvc.SuspendVersioningIgnoringObjectLockForTest(name); err != nil {
		t.Fatalf("suspend versioning: %v", err)
	}
}

func putBody(t *testing.T, bucketName, key, body string) *PutObjectResponse {
	t.Helper()
	res, err := PutObject(&PutObjectRequest{Bucket: bucketName, Key: key, Body: bytes.NewReader([]byte(body)), ContentType: "text/plain"})
	if err != nil {
		t.Fatalf("PutObject %s/%s: %v", bucketName, key, err)
	}
	return res
}

func completeSinglePart(bucketName, key, body string, conditions WriteConditions) (*PutObjectResponse, error) {
	init, err := InitiateMultipart(&InitiateMultipartRequest{Bucket: bucketName, Key: key})
	if err != nil {
		return nil, err
	}
	if _, err := UploadPart(&UploadPartRequest{Bucket: bucketName, Key: key, UploadID: init.UploadID, PartNumber: 1, Body: bytes.NewReader([]byte(body))}); err != nil {
		return nil, err
	}
	return CompleteMultipart(&CompleteMultipartRequest{Bucket: bucketName, Key: key, UploadID: init.UploadID, Parts: []int{1}, Conditions: conditions})
}

func readCurrent(t *testing.T, bucketName, key string) string {
	t.Helper()
	res, err := GetObject(&GetObjectRequest{Bucket: bucketName, Key: key})
	if err != nil {
		t.Fatalf("GetObject %s/%s: %v", bucketName, key, err)
	}
	body, err := io.ReadAll(res.Reader)
	if err != nil {
		t.Fatalf("read %s/%s: %v", bucketName, key, err)
	}
	return string(body)
}

func TestOverwritingLockedObjectIsRefused(t *testing.T) {
	future := time.Now().Add(time.Hour).UnixMilli()
	past := time.Now().Add(-time.Hour).UnixMilli()

	locks := []struct {
		name        string
		mode        string
		retainUntil int64
		legalHold   bool
		wantBlocked bool
	}{
		{name: "compliance", mode: bucketSvc.ObjectLockModeCompliance, retainUntil: future, wantBlocked: true},
		{name: "governance", mode: bucketSvc.ObjectLockModeGovernance, retainUntil: future, wantBlocked: true},
		{name: "legal hold", legalHold: true, wantBlocked: true},
		{name: "expired retention", mode: bucketSvc.ObjectLockModeCompliance, retainUntil: past, wantBlocked: false},
	}

	writers := []struct {
		name  string
		write func(t *testing.T) error
	}{
		{name: "copy", write: func(t *testing.T) error {
			putBody(t, "lockb", "src", "replacement")
			_, err := CopyObject(&CopyObjectRequest{SrcBucket: "lockb", SrcKey: "src", DstBucket: "lockb", DstKey: "locked"})
			return err
		}},
		{name: "complete multipart", write: func(t *testing.T) error {
			_, err := completeSinglePart("lockb", "locked", "replacement", WriteConditions{})
			return err
		}},
	}

	for _, w := range writers {
		for _, l := range locks {
			t.Run(w.name+"/"+l.name, func(t *testing.T) {
				testutil.SetupServer(t)
				setupSuspendedLockBucket(t, "lockb", nil)

				if _, err := PutObject(&PutObjectRequest{
					Bucket: "lockb", Key: "locked", Body: bytes.NewReader([]byte("original")),
					ObjectLockMode: l.mode, ObjectLockRetainUntilMilli: l.retainUntil, ObjectLockLegalHold: l.legalHold,
				}); err != nil {
					t.Fatalf("seed locked object: %v", err)
				}

				err := w.write(t)
				if l.wantBlocked {
					if !errors.Is(err, ErrObjectLockHeld) {
						t.Fatalf("err=%v want ErrObjectLockHeld", err)
					}
					if got := readCurrent(t, "lockb", "locked"); got != "original" {
						t.Fatalf("locked object replaced: %q", got)
					}
					return
				}
				if err != nil {
					t.Fatalf("overwrite of unlocked object: %v", err)
				}
				if got := readCurrent(t, "lockb", "locked"); got != "replacement" {
					t.Fatalf("got %q want replacement", got)
				}
			})
		}
	}
}

func TestMultipartCompleteAppliesInitiateAttributes(t *testing.T) {
	retainUntil := time.Now().Add(48 * time.Hour).UnixMilli()
	headers := storage.ObjectHeaders{
		CacheControl:       "max-age=60",
		ContentDisposition: "attachment",
		ContentEncoding:    "gzip",
		ContentLanguage:    "fr",
		Expires:            "Wed, 21 Oct 2037 07:28:00 GMT",
		UserMetadata:       map[string]string{"owner": "ops"},
	}
	tags := []storage.Tag{{Key: "team", Value: "infra"}}

	tests := []struct {
		name          string
		req           InitiateMultipartRequest
		wantMode      string
		wantRetention func(int64) bool
		wantLegalHold bool
	}{
		{
			name:          "explicit lock headers",
			req:           InitiateMultipartRequest{ObjectLockMode: bucketSvc.ObjectLockModeCompliance, ObjectLockRetainUntilMilli: retainUntil, ObjectLockLegalHold: true},
			wantMode:      bucketSvc.ObjectLockModeCompliance,
			wantRetention: func(got int64) bool { return got == retainUntil },
			wantLegalHold: true,
		},
		{
			name:          "bucket default retention",
			wantMode:      bucketSvc.ObjectLockModeGovernance,
			wantRetention: func(got int64) bool { return got > time.Now().Add(24*time.Hour).UnixMilli() },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			enableVersioning(t, "mpattr")
			if err := bucketSvc.PutObjectLockConfig("mpattr", &bucketSvc.ObjectLockConfig{Enabled: true, DefaultRetention: &bucketSvc.DefaultRetention{Mode: bucketSvc.ObjectLockModeGovernance, Days: 2}}); err != nil {
				t.Fatalf("PutObjectLockConfig: %v", err)
			}

			req := tc.req
			req.Bucket, req.Key = "mpattr", "k"
			req.Headers, req.Tags, req.ChecksumAlgorithm = headers, tags, "sha256"
			init, err := InitiateMultipart(&req)
			if err != nil {
				t.Fatalf("InitiateMultipart: %v", err)
			}
			if _, err := UploadPart(&UploadPartRequest{Bucket: "mpattr", Key: "k", UploadID: init.UploadID, PartNumber: 1, Body: bytes.NewReader([]byte("body")), ChecksumAlgorithm: "sha256", ChecksumValue: "n4bQgYhMfWWaL+qgxVrQFaO/TxsrC4Is0V1sFbDwCgg="}); err != nil {
				t.Fatalf("UploadPart: %v", err)
			}
			if _, err := CompleteMultipart(&CompleteMultipartRequest{Bucket: "mpattr", Key: "k", UploadID: init.UploadID, Parts: []int{1}}); err != nil {
				t.Fatalf("CompleteMultipart: %v", err)
			}

			m, err := GetMetadata("mpattr", "k")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if m.CacheControl != headers.CacheControl || m.ContentDisposition != headers.ContentDisposition || m.ContentEncoding != headers.ContentEncoding || m.ContentLanguage != headers.ContentLanguage || m.Expires != headers.Expires || m.UserMetadata["owner"] != "ops" {
				t.Errorf("headers not carried: %+v", m.ObjectHeaders)
			}
			if len(m.Tags) != 1 || m.Tags[0] != tags[0] {
				t.Errorf("tags=%v want %v", m.Tags, tags)
			}
			if m.ChecksumAlgorithm != "sha256" || m.ChecksumValue == "" {
				t.Errorf("checksum algo=%q value=%q", m.ChecksumAlgorithm, m.ChecksumValue)
			}
			if m.ObjectLockMode != tc.wantMode || !tc.wantRetention(m.ObjectLockRetainUntilMilli) || m.ObjectLockLegalHold != tc.wantLegalHold {
				t.Errorf("lock mode=%q until=%d hold=%v", m.ObjectLockMode, m.ObjectLockRetainUntilMilli, m.ObjectLockLegalHold)
			}
		})
	}
}

func TestCopyObjectDirectives(t *testing.T) {
	srcHeaders := storage.ObjectHeaders{CacheControl: "max-age=10", ContentDisposition: "inline", UserMetadata: map[string]string{"color": "blue"}}
	srcTags := []storage.Tag{{Key: "src", Value: "1"}}
	newHeaders := storage.ObjectHeaders{ContentLanguage: "de", UserMetadata: map[string]string{"shape": "round"}}
	newTags := []storage.Tag{{Key: "dst", Value: "2"}}

	tests := []struct {
		name            string
		metadata        string
		tagging         string
		wantHeaders     storage.ObjectHeaders
		wantContentType string
		wantTags        []storage.Tag
	}{
		{name: "copy both", metadata: DirectiveCopy, tagging: DirectiveCopy, wantHeaders: srcHeaders, wantContentType: "text/plain", wantTags: srcTags},
		{name: "replace metadata", metadata: DirectiveReplace, tagging: DirectiveCopy, wantHeaders: newHeaders, wantContentType: "application/json", wantTags: srcTags},
		{name: "replace tags", metadata: DirectiveCopy, tagging: DirectiveReplace, wantHeaders: srcHeaders, wantContentType: "text/plain", wantTags: newTags},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "cpd")
			if _, err := PutObject(&PutObjectRequest{Bucket: "cpd", Key: "src", Body: bytes.NewReader([]byte("x")), ContentType: "text/plain", Headers: srcHeaders, Tags: srcTags}); err != nil {
				t.Fatalf("PutObject: %v", err)
			}

			if _, err := CopyObject(&CopyObjectRequest{
				SrcBucket: "cpd", SrcKey: "src", DstBucket: "cpd", DstKey: "dst",
				MetadataDirective: tc.metadata, ContentType: "application/json", Headers: newHeaders,
				TaggingDirective: tc.tagging, Tags: newTags,
			}); err != nil {
				t.Fatalf("CopyObject: %v", err)
			}

			m, err := GetMetadata("cpd", "dst")
			if err != nil {
				t.Fatalf("GetMetadata: %v", err)
			}
			if m.ContentType != tc.wantContentType {
				t.Errorf("content type=%q want %q", m.ContentType, tc.wantContentType)
			}
			if m.CacheControl != tc.wantHeaders.CacheControl || m.ContentDisposition != tc.wantHeaders.ContentDisposition || m.ContentLanguage != tc.wantHeaders.ContentLanguage || len(m.UserMetadata) != len(tc.wantHeaders.UserMetadata) {
				t.Errorf("headers=%+v want %+v", m.ObjectHeaders, tc.wantHeaders)
			}
			for k, v := range tc.wantHeaders.UserMetadata {
				if m.UserMetadata[k] != v {
					t.Errorf("user metadata %s=%q want %q", k, m.UserMetadata[k], v)
				}
			}
			if len(m.Tags) != len(tc.wantTags) || m.Tags[0] != tc.wantTags[0] {
				t.Errorf("tags=%v want %v", m.Tags, tc.wantTags)
			}
		})
	}
}

func TestCopyObjectAppliesDefaultRetention(t *testing.T) {
	testutil.SetupServer(t)
	enableVersioning(t, "cpret")
	if err := bucketSvc.PutObjectLockConfig("cpret", &bucketSvc.ObjectLockConfig{Enabled: true, DefaultRetention: &bucketSvc.DefaultRetention{Mode: bucketSvc.ObjectLockModeCompliance, Days: 1}}); err != nil {
		t.Fatalf("PutObjectLockConfig: %v", err)
	}
	setupMpuBucket(t, "plain")
	putBody(t, "plain", "src", "x")

	if _, err := CopyObject(&CopyObjectRequest{SrcBucket: "plain", SrcKey: "src", DstBucket: "cpret", DstKey: "dst"}); err != nil {
		t.Fatalf("CopyObject: %v", err)
	}

	m, err := GetMetadata("cpret", "dst")
	if err != nil {
		t.Fatalf("GetMetadata: %v", err)
	}
	if m.ObjectLockMode != bucketSvc.ObjectLockModeCompliance || m.ObjectLockRetainUntilMilli <= time.Now().UnixMilli() {
		t.Fatalf("default retention not applied: mode=%q until=%d", m.ObjectLockMode, m.ObjectLockRetainUntilMilli)
	}
}

func versionIDs(t *testing.T, bucketName, key string) map[string]bool {
	t.Helper()
	versions, err := storage.ListObjectVersions(bucketName, key)
	if err != nil {
		t.Fatalf("ListObjectVersions: %v", err)
	}
	out := map[string]bool{}
	for _, v := range versions {
		out[v.VersionID] = v.IsDeleteMarker
	}
	return out
}

func TestSuspendedVersioningUsesNullVersion(t *testing.T) {
	testutil.SetupServer(t)
	enableVersioning(t, "susp")

	v1 := putBody(t, "susp", "k", "enabled-v1")
	if _, err := bucketSvc.UpdateVersioning("susp", false); err != nil {
		t.Fatalf("suspend: %v", err)
	}

	first := putBody(t, "susp", "k", "null-a")
	if first.VersionID != NullVersionID {
		t.Fatalf("suspended put version=%q want null", first.VersionID)
	}
	putBody(t, "susp", "k", "null-b")

	ids := versionIDs(t, "susp", "k")
	nullIsMarker, hasNull := ids[NullVersionID]
	if len(ids) != 2 || !hasNull || nullIsMarker || ids[v1.VersionID] {
		t.Fatalf("versions=%v want {%s, null}", ids, v1.VersionID)
	}
	if got := readCurrent(t, "susp", "k"); got != "null-b" {
		t.Fatalf("current=%q want null-b", got)
	}

	old, err := GetObject(&GetObjectRequest{Bucket: "susp", Key: "k", VersionID: v1.VersionID})
	if err != nil {
		t.Fatalf("get enabled-era version: %v", err)
	}
	if body, _ := io.ReadAll(old.Reader); string(body) != "enabled-v1" {
		t.Fatalf("enabled-era version body=%q", body)
	}

	del, err := DeleteObject(&DeleteObjectRequest{Bucket: "susp", Key: "k"})
	if err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	if !del.IsDeleteMarker || del.VersionID != NullVersionID {
		t.Fatalf("delete=%+v want null delete marker", del)
	}

	ids = versionIDs(t, "susp", "k")
	if len(ids) != 2 || !ids[NullVersionID] {
		t.Fatalf("versions after delete=%v want null delete marker replacing null version", ids)
	}
	if _, err := GetObject(&GetObjectRequest{Bucket: "susp", Key: "k"}); err == nil {
		t.Fatal("GET after suspended delete should miss")
	}
}

func TestEnablingVersioningKeepsPreexistingObjectAsNullVersion(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "late")
	putBody(t, "late", "k", "before")

	if _, err := bucketSvc.UpdateVersioning("late", true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	putBody(t, "late", "k", "after")

	res, err := GetObject(&GetObjectRequest{Bucket: "late", Key: "k", VersionID: NullVersionID})
	if err != nil {
		t.Fatalf("get null version: %v", err)
	}
	if body, _ := io.ReadAll(res.Reader); string(body) != "before" {
		t.Fatalf("null version body=%q want before", body)
	}
}

func TestDeletingCurrentVersionPromotesNewestRemaining(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(t *testing.T) (deleteID string)
		wantBody string
		wantMiss bool
	}{
		{
			name: "remove delete marker restores previous version",
			setup: func(t *testing.T) string {
				putBody(t, "prom", "k", "v1")
				putBody(t, "prom", "k", "v2")
				del, err := DeleteObject(&DeleteObjectRequest{Bucket: "prom", Key: "k"})
				if err != nil {
					t.Fatalf("DeleteObject: %v", err)
				}
				return del.VersionID
			},
			wantBody: "v2",
		},
		{
			name: "remove current version restores previous version",
			setup: func(t *testing.T) string {
				putBody(t, "prom", "k", "v1")
				return putBody(t, "prom", "k", "v2").VersionID
			},
			wantBody: "v1",
		},
		{
			name: "remove non-current version keeps current",
			setup: func(t *testing.T) string {
				v1 := putBody(t, "prom", "k", "v1")
				putBody(t, "prom", "k", "v2")
				return v1.VersionID
			},
			wantBody: "v2",
		},
		{
			name: "remove version over older delete marker leaves key deleted",
			setup: func(t *testing.T) string {
				putBody(t, "prom", "k", "v1")
				if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "prom", Key: "k"}); err != nil {
					t.Fatalf("DeleteObject: %v", err)
				}
				return putBody(t, "prom", "k", "v2").VersionID
			},
			wantMiss: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			enableVersioning(t, "prom")
			id := tc.setup(t)

			if _, err := DeleteObject(&DeleteObjectRequest{Bucket: "prom", Key: "k", VersionID: id}); err != nil {
				t.Fatalf("delete version %s: %v", id, err)
			}

			if tc.wantMiss {
				m, err := GetMetadata("prom", "k")
				if err != nil || !m.IsDeleteMarker {
					t.Fatalf("current=%+v err=%v want delete marker", m, err)
				}
				return
			}
			if got := readCurrent(t, "prom", "k"); got != tc.wantBody {
				t.Fatalf("current=%q want %q", got, tc.wantBody)
			}
		})
	}
}

func TestConcurrentConditionalCreatesAdmitOneWriter(t *testing.T) {
	writers := []struct {
		name  string
		write func(i int) error
	}{
		{name: "put", write: func(i int) error {
			_, err := PutObject(&PutObjectRequest{Bucket: "cond", Key: "lock", Body: bytes.NewReader([]byte{byte(i)}), Conditions: WriteConditions{IfNoneMatch: "*"}})
			return err
		}},
		{name: "complete multipart", write: func(i int) error {
			_, err := completeSinglePart("cond", "lock", string(rune('a'+i)), WriteConditions{IfNoneMatch: "*"})
			return err
		}},
	}

	const attempts = 16

	for _, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "cond")

			errs := make([]error, attempts)
			var wg sync.WaitGroup
			for i := range attempts {
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs[i] = w.write(i)
				}()
			}
			wg.Wait()

			succeeded := 0
			for _, err := range errs {
				switch {
				case err == nil:
					succeeded++
				case !errors.Is(err, ErrPreconditionFailed):
					t.Fatalf("unexpected error: %v", err)
				}
			}
			if succeeded != 1 {
				t.Fatalf("%d conditional creates succeeded, want exactly 1", succeeded)
			}
		})
	}
}

func TestCompleteMultipartHonoursConditions(t *testing.T) {
	tests := []struct {
		name       string
		conditions func(etag string) WriteConditions
		wantErr    error
	}{
		{name: "if-none-match star on existing key", conditions: func(string) WriteConditions { return WriteConditions{IfNoneMatch: "*"} }, wantErr: ErrPreconditionFailed},
		{name: "if-match current etag", conditions: func(etag string) WriteConditions { return WriteConditions{IfMatch: etag} }},
		{name: "if-match stale etag", conditions: func(string) WriteConditions { return WriteConditions{IfMatch: `"0123"`} }, wantErr: ErrPreconditionFailed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testutil.SetupServer(t)
			setupMpuBucket(t, "mpcond")
			existing := putBody(t, "mpcond", "k", "existing")

			_, err := completeSinglePart("mpcond", "k", "new", tc.conditions(existing.ETag))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v want %v", err, tc.wantErr)
			}

			want := "new"
			if tc.wantErr != nil {
				want = "existing"
			}
			if got := readCurrent(t, "mpcond", "k"); got != want {
				t.Fatalf("current=%q want %q", got, want)
			}
		})
	}
}

func TestCopyObjectHonoursDestinationConditions(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "cpcond")
	putBody(t, "cpcond", "src", "src")
	putBody(t, "cpcond", "dst", "dst")

	_, err := CopyObject(&CopyObjectRequest{SrcBucket: "cpcond", SrcKey: "src", DstBucket: "cpcond", DstKey: "dst", DstConditions: WriteConditions{IfNoneMatch: "*"}})
	if !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("err=%v want ErrPreconditionFailed", err)
	}
	if got := readCurrent(t, "cpcond", "dst"); got != "dst" {
		t.Fatalf("destination overwritten: %q", got)
	}
}

func TestDeleteOnlyIfHoldsKeyAgainstConcurrentWrites(t *testing.T) {
	testutil.SetupServer(t)
	setupMpuBucket(t, "lcrace")
	stale := putBody(t, "lcrace", "k", "stale")

	var wg sync.WaitGroup
	_, err := DeleteObject(&DeleteObjectRequest{Bucket: "lcrace", Key: "k", OnlyIf: func(m *storage.Metadatas) bool {
		wg.Add(1)
		go func() {
			defer wg.Done()
			putBody(t, "lcrace", "k", "fresh")
		}()
		return m != nil && m.ETag == stale.ETag
	}})
	if err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	wg.Wait()

	if got := readCurrent(t, "lcrace", "k"); got != "fresh" {
		t.Fatalf("current=%q want fresh: write racing the expiry was lost", got)
	}

	_, err = DeleteObject(&DeleteObjectRequest{Bucket: "lcrace", Key: "k", OnlyIf: func(m *storage.Metadatas) bool { return m != nil && m.ETag == stale.ETag }})
	if !errors.Is(err, ErrPreconditionFailed) {
		t.Fatalf("err=%v want ErrPreconditionFailed for a changed object", err)
	}
}

func TestCopyConditionsUseSecondResolution(t *testing.T) {
	createdAt := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC).Add(750 * time.Millisecond).UnixMilli()
	lastModified := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC).UnixMilli()
	src := &storage.Metadatas{ETag: `"abc"`, CreatedAt: createdAt}

	tests := []struct {
		name    string
		cond    CopyConditions
		wantErr bool
	}{
		{name: "unmodified since last-modified", cond: CopyConditions{IfUnmodifiedSince: lastModified}},
		{name: "modified since last-modified", cond: CopyConditions{IfModifiedSince: lastModified}, wantErr: true},
		{name: "if-match wins over failing unmodified-since", cond: CopyConditions{IfMatch: `"abc"`, IfUnmodifiedSince: lastModified - 1000}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := checkCopyConditions(src, tc.cond)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
