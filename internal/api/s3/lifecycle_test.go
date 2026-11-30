package s3

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/lifecycle"
	"github.com/anclavehq/hangar/internal/storage"
)

func TestS3LifecyclePutGetDelete(t *testing.T) {
	s := newS3TestServer(t)

	if r := s.do(t, http.MethodPut, "/lcb", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", r.StatusCode)
	}

	cfg := lifecycleConfigurationXML{Rules: []lifecycleRuleXML{{
		ID:         "expire-tmp",
		Status:     "Enabled",
		Filter:     &lifecycleFilterXML{Prefix: stringPtr("tmp/")},
		Expiration: &lifecycleExpirationXML{Days: intPtr(30)},
	}}}
	body, _ := xml.Marshal(cfg)

	if r := s.do(t, http.MethodPut, "/lcb", "lifecycle=", body); r.StatusCode != http.StatusOK {
		t.Fatalf("put: %d", r.StatusCode)
	}

	got := getLifecycleXML(t, s, "/lcb")
	if len(got.Rules) != 1 || got.Rules[0].Expiration == nil || got.Rules[0].Expiration.Days == nil || *got.Rules[0].Expiration.Days != 30 {
		t.Fatalf("got=%+v", got)
	}

	if r := s.do(t, http.MethodDelete, "/lcb", "lifecycle=", nil); r.StatusCode != http.StatusNoContent {
		t.Fatalf("delete: %d", r.StatusCode)
	}

	if r := s.do(t, http.MethodGet, "/lcb", "lifecycle=", nil); r.StatusCode != http.StatusNotFound {
		t.Fatalf("after delete: %d", r.StatusCode)
	}
}

func getLifecycleXML(t *testing.T, s *s3TestServer, path string) lifecycleConfigurationXML {
	t.Helper()
	resp := s.do(t, http.MethodGet, path, "lifecycle=", nil)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get lifecycle: %d", resp.StatusCode)
	}

	var got lifecycleConfigurationXML
	if err := xml.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return got
}

func lifecycleBody(rule string) []byte {
	return []byte("<LifecycleConfiguration><Rule>" + rule + "</Rule></LifecycleConfiguration>")
}

func int64Ptr(v int64) *int64 { return &v }

func TestS3LifecycleFilterRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		rule string
		want *lifecycleFilterXML
	}{
		{
			name: "legacy top-level prefix",
			rule: `<Status>Enabled</Status><Prefix>logs/</Prefix><Expiration><Days>1</Days></Expiration>`,
			want: &lifecycleFilterXML{Prefix: stringPtr("logs/")},
		},
		{
			name: "empty filter",
			rule: `<Status>Enabled</Status><Filter></Filter><Expiration><Days>1</Days></Expiration>`,
			want: &lifecycleFilterXML{Prefix: stringPtr("")},
		},
		{
			name: "tag only",
			rule: `<Status>Enabled</Status><Filter><Tag><Key>class</Key><Value>tmp</Value></Tag></Filter><Expiration><Days>1</Days></Expiration>`,
			want: &lifecycleFilterXML{Tags: []lifecycleTagXML{{Key: "class", Value: "tmp"}}},
		},
		{
			name: "size only",
			rule: `<Status>Enabled</Status><Filter><ObjectSizeGreaterThan>1024</ObjectSizeGreaterThan></Filter><Expiration><Days>1</Days></Expiration>`,
			want: &lifecycleFilterXML{ObjectSizeGreaterThan: int64Ptr(1024)},
		},
		{
			name: "and of every condition",
			rule: `<Status>Enabled</Status><Filter><And><Prefix>tmp/</Prefix><Tag><Key>a</Key><Value>1</Value></Tag><Tag><Key>b</Key><Value>2</Value></Tag><ObjectSizeGreaterThan>10</ObjectSizeGreaterThan><ObjectSizeLessThan>100</ObjectSizeLessThan></And></Filter><Expiration><Days>1</Days></Expiration>`,
			want: &lifecycleFilterXML{And: &lifecycleAndXML{
				Prefix:                stringPtr("tmp/"),
				Tags:                  []lifecycleTagXML{{Key: "a", Value: "1"}, {Key: "b", Value: "2"}},
				ObjectSizeGreaterThan: int64Ptr(10),
				ObjectSizeLessThan:    int64Ptr(100),
			}},
		},
	}

	s := newS3TestServer(t)
	if r := s.do(t, http.MethodPut, "/lcf", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", r.StatusCode)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := s.do(t, http.MethodPut, "/lcf", "lifecycle=", lifecycleBody(tt.rule))
			r.Body.Close()
			if r.StatusCode != http.StatusOK {
				t.Fatalf("put: %d", r.StatusCode)
			}

			got := getLifecycleXML(t, s, "/lcf")
			if len(got.Rules) != 1 {
				t.Fatalf("rules=%d want 1", len(got.Rules))
			}

			gotFilter := got.Rules[0].Filter
			if gotFilter != nil && len(gotFilter.Tags) == 0 {
				gotFilter.Tags = nil
			}
			if gotFilter != nil && gotFilter.And != nil && len(gotFilter.And.Tags) == 0 {
				gotFilter.And.Tags = nil
			}
			if !reflect.DeepEqual(gotFilter, tt.want) {
				t.Fatalf("filter=%+v want=%+v", gotFilter, tt.want)
			}
		})
	}
}

func TestS3LifecycleRejectsInvalid(t *testing.T) {
	tests := []struct {
		name     string
		body     []byte
		wantCode string
	}{
		{name: "empty", body: nil, wantCode: "MalformedXML"},
		{name: "no rules", body: []byte(`<LifecycleConfiguration/>`), wantCode: "MalformedXML"},
		{name: "rule without action", body: lifecycleBody(`<Status>Enabled</Status>`), wantCode: "MalformedXML"},
		{name: "bad status", body: lifecycleBody(`<Status>On</Status><Expiration><Days>1</Days></Expiration>`), wantCode: "MalformedXML"},
		{name: "prefix and filter", body: lifecycleBody(`<Status>Enabled</Status><Prefix>a</Prefix><Filter><Prefix>b</Prefix></Filter><Expiration><Days>1</Days></Expiration>`), wantCode: "MalformedXML"},
		{name: "filter with two conditions", body: lifecycleBody(`<Status>Enabled</Status><Filter><Prefix>a</Prefix><Tag><Key>k</Key><Value>v</Value></Tag></Filter><Expiration><Days>1</Days></Expiration>`), wantCode: "MalformedXML"},
		{name: "filter with two tags", body: lifecycleBody(`<Status>Enabled</Status><Filter><Tag><Key>a</Key><Value>1</Value></Tag><Tag><Key>b</Key><Value>2</Value></Tag></Filter><Expiration><Days>1</Days></Expiration>`), wantCode: "MalformedXML"},
		{name: "zero days", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Expiration><Days>0</Days></Expiration>`), wantCode: "InvalidArgument"},
		{name: "zero abort days", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><AbortIncompleteMultipartUpload><DaysAfterInitiation>0</DaysAfterInitiation></AbortIncompleteMultipartUpload>`), wantCode: "InvalidArgument"},
		{name: "duplicate tag keys", body: lifecycleBody(`<Status>Enabled</Status><Filter><And><Tag><Key>a</Key><Value>1</Value></Tag><Tag><Key>a</Key><Value>2</Value></Tag></And></Filter><Expiration><Days>1</Days></Expiration>`), wantCode: "InvalidArgument"},
		{name: "empty tag key", body: lifecycleBody(`<Status>Enabled</Status><Filter><Tag><Key></Key><Value>1</Value></Tag></Filter><Expiration><Days>1</Days></Expiration>`), wantCode: "InvalidArgument"},
		{name: "size range inverted", body: lifecycleBody(`<Status>Enabled</Status><Filter><And><ObjectSizeGreaterThan>100</ObjectSizeGreaterThan><ObjectSizeLessThan>10</ObjectSizeLessThan></And></Filter><Expiration><Days>1</Days></Expiration>`), wantCode: "InvalidArgument"},
		{name: "abort with tag filter", body: lifecycleBody(`<Status>Enabled</Status><Filter><Tag><Key>a</Key><Value>1</Value></Tag></Filter><AbortIncompleteMultipartUpload><DaysAfterInitiation>1</DaysAfterInitiation></AbortIncompleteMultipartUpload>`), wantCode: "InvalidArgument"},
		{name: "duplicate rule ids", body: []byte(`<LifecycleConfiguration><Rule><ID>x</ID><Status>Enabled</Status><Filter></Filter><Expiration><Days>1</Days></Expiration></Rule><Rule><ID>x</ID><Status>Enabled</Status><Filter></Filter><Expiration><Days>2</Days></Expiration></Rule></LifecycleConfiguration>`), wantCode: "InvalidArgument"},
		{name: "empty expiration", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Expiration></Expiration>`), wantCode: "MalformedXML"},
		{name: "days and date", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Expiration><Days>1</Days><Date>2030-01-01T00:00:00Z</Date></Expiration>`), wantCode: "MalformedXML"},
		{name: "date not at midnight", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Expiration><Date>2030-01-01T10:00:00Z</Date></Expiration>`), wantCode: "InvalidArgument"},
		{name: "unparsable date", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Expiration><Date>tomorrow</Date></Expiration>`), wantCode: "InvalidArgument"},
		{name: "delete marker with days", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Expiration><Days>1</Days><ExpiredObjectDeleteMarker>true</ExpiredObjectDeleteMarker></Expiration>`), wantCode: "InvalidArgument"},
		{name: "delete marker with tag filter", body: lifecycleBody(`<Status>Enabled</Status><Filter><Tag><Key>a</Key><Value>1</Value></Tag></Filter><Expiration><ExpiredObjectDeleteMarker>true</ExpiredObjectDeleteMarker></Expiration>`), wantCode: "InvalidArgument"},
		{name: "noncurrent without days", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><NoncurrentVersionExpiration></NoncurrentVersionExpiration>`), wantCode: "InvalidArgument"},
		{name: "noncurrent zero days", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><NoncurrentVersionExpiration><NoncurrentDays>0</NoncurrentDays></NoncurrentVersionExpiration>`), wantCode: "InvalidArgument"},
		{name: "zero newer noncurrent versions", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><NoncurrentVersionExpiration><NoncurrentDays>1</NoncurrentDays><NewerNoncurrentVersions>0</NewerNoncurrentVersions></NoncurrentVersionExpiration>`), wantCode: "InvalidArgument"},
		{name: "too many newer noncurrent versions", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><NoncurrentVersionExpiration><NoncurrentDays>1</NoncurrentDays><NewerNoncurrentVersions>101</NewerNoncurrentVersions></NoncurrentVersionExpiration>`), wantCode: "InvalidArgument"},
		{name: "transition", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Transition><Days>30</Days><StorageClass>GLACIER</StorageClass></Transition>`), wantCode: "InvalidStorageClass"},
		{name: "transition next to expiration", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><Expiration><Days>60</Days></Expiration><Transition><Days>30</Days><StorageClass>STANDARD_IA</StorageClass></Transition>`), wantCode: "InvalidStorageClass"},
		{name: "noncurrent transition", body: lifecycleBody(`<Status>Enabled</Status><Filter></Filter><NoncurrentVersionTransition><NoncurrentDays>30</NoncurrentDays><StorageClass>GLACIER</StorageClass></NoncurrentVersionTransition>`), wantCode: "InvalidStorageClass"},
		{name: "rule id too long", body: lifecycleBody(`<ID>` + strings.Repeat("a", 256) + `</ID><Status>Enabled</Status><Filter></Filter><Expiration><Days>1</Days></Expiration>`), wantCode: "InvalidArgument"},
	}

	s := newS3TestServer(t)
	if r := s.do(t, http.MethodPut, "/lcb2", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", r.StatusCode)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := s.do(t, http.MethodPut, "/lcb2", "lifecycle=", tt.body)
			payload, _ := io.ReadAll(r.Body)
			r.Body.Close()

			if r.StatusCode != http.StatusBadRequest {
				t.Fatalf("status=%d want=400 body=%s", r.StatusCode, payload)
			}
			if !strings.Contains(string(payload), "<Code>"+tt.wantCode+"</Code>") {
				t.Fatalf("body=%s want code %s", payload, tt.wantCode)
			}
		})
	}
}

func TestS3LifecycleExpirationRoundTrip(t *testing.T) {
	marker := true
	date := "2030-01-01T00:00:00.000Z"

	tests := []struct {
		name string
		rule string
		want *lifecycleExpirationXML
	}{
		{
			name: "date",
			rule: `<Status>Enabled</Status><Filter></Filter><Expiration><Date>2030-01-01T00:00:00Z</Date></Expiration>`,
			want: &lifecycleExpirationXML{Date: &date},
		},
		{
			name: "date only",
			rule: `<Status>Enabled</Status><Filter></Filter><Expiration><Date>2030-01-01</Date></Expiration>`,
			want: &lifecycleExpirationXML{Date: &date},
		},
		{
			name: "expired object delete marker",
			rule: `<Status>Enabled</Status><Filter><Prefix>a/</Prefix></Filter><Expiration><ExpiredObjectDeleteMarker>true</ExpiredObjectDeleteMarker></Expiration>`,
			want: &lifecycleExpirationXML{ExpiredObjectDeleteMarker: &marker},
		},
	}

	s := newS3TestServer(t)
	if r := s.do(t, http.MethodPut, "/lce", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", r.StatusCode)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := s.do(t, http.MethodPut, "/lce", "lifecycle=", lifecycleBody(tt.rule))
			r.Body.Close()
			if r.StatusCode != http.StatusOK {
				t.Fatalf("put: %d", r.StatusCode)
			}

			got := getLifecycleXML(t, s, "/lce")
			if len(got.Rules) != 1 || !reflect.DeepEqual(got.Rules[0].Expiration, tt.want) {
				t.Fatalf("expiration=%+v want=%+v", got.Rules[0].Expiration, tt.want)
			}
		})
	}
}

func TestS3LifecycleNoncurrentRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		rule string
		want *lifecycleNoncurrentExpirationXML
	}{
		{
			name: "days only",
			rule: `<Status>Enabled</Status><Filter></Filter><NoncurrentVersionExpiration><NoncurrentDays>30</NoncurrentDays></NoncurrentVersionExpiration>`,
			want: &lifecycleNoncurrentExpirationXML{NoncurrentDays: intPtr(30)},
		},
		{
			name: "days and newer versions",
			rule: `<Status>Enabled</Status><Filter></Filter><NoncurrentVersionExpiration><NoncurrentDays>7</NoncurrentDays><NewerNoncurrentVersions>3</NewerNoncurrentVersions></NoncurrentVersionExpiration>`,
			want: &lifecycleNoncurrentExpirationXML{NoncurrentDays: intPtr(7), NewerNoncurrentVersions: intPtr(3)},
		},
	}

	s := newS3TestServer(t)
	if r := s.do(t, http.MethodPut, "/lcnv", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", r.StatusCode)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := s.do(t, http.MethodPut, "/lcnv", "lifecycle=", lifecycleBody(tt.rule))
			r.Body.Close()
			if r.StatusCode != http.StatusOK {
				t.Fatalf("put: %d", r.StatusCode)
			}

			got := getLifecycleXML(t, s, "/lcnv")
			if len(got.Rules) != 1 || !reflect.DeepEqual(got.Rules[0].NoncurrentVersionExpiration, tt.want) {
				t.Fatalf("noncurrent=%+v want=%+v", got.Rules[0].NoncurrentVersionExpiration, tt.want)
			}
		})
	}
}

func ageObject(t *testing.T, bucketName, key string, days int, tags []storage.Tag) {
	t.Helper()
	m, err := storage.GetMetadataFromBucket(bucketName, key)
	if err != nil {
		t.Fatalf("get meta %s: %v", key, err)
	}
	m.CreatedAt = time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	m.Tags = tags
	if err := storage.StoreMetadataInBucket(bucketName, m); err != nil {
		t.Fatalf("store meta %s: %v", key, err)
	}
}

func TestS3LifecycleTagFilterOnlyExpiresTaggedObjects(t *testing.T) {
	s := newS3TestServer(t)
	if r := s.do(t, http.MethodPut, "/lct", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create: %d", r.StatusCode)
	}

	rule := `<Status>Enabled</Status><Filter><Tag><Key>class</Key><Value>tmp</Value></Tag></Filter><Expiration><Days>1</Days></Expiration>`
	if r := s.do(t, http.MethodPut, "/lct", "lifecycle=", lifecycleBody(rule)); r.StatusCode != http.StatusOK {
		t.Fatalf("put lifecycle: %d", r.StatusCode)
	}

	for _, key := range []string{"tagged", "untagged"} {
		if r := s.do(t, http.MethodPut, "/lct/"+key, "", []byte("x")); r.StatusCode != http.StatusOK {
			t.Fatalf("put %s: %d", key, r.StatusCode)
		}
	}
	ageObject(t, "lct", "tagged", 10, []storage.Tag{{Key: "class", Value: "tmp"}})
	ageObject(t, "lct", "untagged", 10, nil)

	if _, err := lifecycle.Run(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}

	tests := []struct {
		key         string
		wantSurvive bool
	}{
		{key: "tagged", wantSurvive: false},
		{key: "untagged", wantSurvive: true},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			_, err := storage.GetMetadataFromBucket("lct", tt.key)
			if survived := err == nil; survived != tt.wantSurvive {
				t.Fatalf("survived=%v want=%v (err=%v)", survived, tt.wantSurvive, err)
			}
		})
	}
}
