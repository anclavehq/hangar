package s3

import (
	"crypto/md5"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
)

func (s *s3TestServer) postPolicy(t *testing.T, bucketName string, form postPolicyForm) (*http.Response, string) {
	t.Helper()

	body, ct := buildPostPolicyFormWith(t, s.key.AccessKeyID, s.key.SecretKey, bucketName, form, []byte("hello"))
	req, err := http.NewRequest(http.MethodPost, s.url+"/"+bucketName, body)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", ct)

	client := &http.Client{
		Timeout:       s.client.Timeout,
		Transport:     s.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}

	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(raw)
}

func sseCFormFields(key []byte) map[string]string {
	sum := md5.Sum(key)
	return map[string]string{
		"x-amz-server-side-encryption-customer-algorithm": "AES256",
		"x-amz-server-side-encryption-customer-key":       base64.StdEncoding.EncodeToString(key),
		"x-amz-server-side-encryption-customer-key-MD5":   base64.StdEncoding.EncodeToString(sum[:]),
	}
}

func seedObjectLockBucket(t *testing.T, name string) {
	t.Helper()

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: name}); err != nil {
		t.Fatalf("create bucket: %v", err)
	}
	if _, err := bucket.UpdateVersioning(name, true); err != nil {
		t.Fatalf("versioning: %v", err)
	}
	if err := bucket.PutObjectLockConfig(name, &bucket.ObjectLockConfig{Enabled: true}); err != nil {
		t.Fatalf("object lock: %v", err)
	}
}

func TestS3PostPolicyObjectFields(t *testing.T) {
	customerKey := make([]byte, 32)
	for i := range customerKey {
		customerKey[i] = byte(i)
	}

	badMD5 := sseCFormFields(customerKey)
	badMD5["x-amz-server-side-encryption-customer-key-MD5"] = base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))

	retainUntil := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	duplicateTags := "<Tagging><TagSet>" + strings.Repeat("<Tag><Key>k</Key><Value>v</Value></Tag>", 2) + "</TagSet></Tagging>"

	tests := []struct {
		name       string
		lockBucket bool
		fields     map[string]string
		wantStatus int
		wantCode   string
		check      func(t *testing.T, m *storage.Metadatas, resp *http.Response)
	}{
		{
			name:       "sse-s3 field encrypts the object",
			fields:     map[string]string{"x-amz-server-side-encryption": "AES256"},
			wantStatus: http.StatusNoContent,
			check: func(t *testing.T, m *storage.Metadatas, resp *http.Response) {
				if m.SSEAlgorithm != object.SSEAlgoS3 {
					t.Fatalf("sse algorithm=%q want %q", m.SSEAlgorithm, object.SSEAlgoS3)
				}
				if got := resp.Header.Get("x-amz-server-side-encryption"); got != "AES256" {
					t.Fatalf("sse echo=%q want AES256", got)
				}
			},
		},
		{
			name:       "aws:kms field encrypts with the default kms key",
			fields:     map[string]string{"x-amz-server-side-encryption": "aws:kms"},
			wantStatus: http.StatusNoContent,
			check: func(t *testing.T, m *storage.Metadatas, resp *http.Response) {
				if m.SSEAlgorithm != object.SSEAlgoKMS || m.SSEKeyID != "hangar-default" {
					t.Fatalf("sse algorithm=%q key=%q", m.SSEAlgorithm, m.SSEKeyID)
				}
				if got := resp.Header.Get("x-amz-server-side-encryption-aws-kms-key-id"); got != "hangar-default" {
					t.Fatalf("kms key echo=%q", got)
				}
			},
		},
		{
			name:       "unsupported sse algorithm field is rejected like PutObject",
			fields:     map[string]string{"x-amz-server-side-encryption": "aws:kms:dsse"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidArgument",
		},
		{
			name:       "sse-c fields encrypt with the customer key",
			fields:     sseCFormFields(customerKey),
			wantStatus: http.StatusNoContent,
			check: func(t *testing.T, m *storage.Metadatas, resp *http.Response) {
				if m.SSEAlgorithm != object.SSEAlgoC {
					t.Fatalf("sse algorithm=%q want %q", m.SSEAlgorithm, object.SSEAlgoC)
				}
				if resp.Header.Get("x-amz-server-side-encryption-customer-key-MD5") == "" {
					t.Fatal("missing sse-c key md5 echo")
				}
			},
		},
		{
			name:       "sse-c key md5 mismatch is rejected",
			fields:     badMD5,
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidArgument",
		},
		{
			name:       "tagging field stores the tag set",
			fields:     map[string]string{"tagging": "<Tagging><TagSet><Tag><Key>team</Key><Value>web</Value></Tag></TagSet></Tagging>"},
			wantStatus: http.StatusNoContent,
			check: func(t *testing.T, m *storage.Metadatas, _ *http.Response) {
				if len(m.Tags) != 1 || m.Tags[0].Key != "team" || m.Tags[0].Value != "web" {
					t.Fatalf("tags=%+v", m.Tags)
				}
			},
		},
		{
			name:       "malformed tagging document is rejected",
			fields:     map[string]string{"tagging": "<Tagging><TagSet>"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "MalformedXML",
		},
		{
			name:       "duplicate tag keys are rejected",
			fields:     map[string]string{"tagging": duplicateTags},
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidTag",
		},
		{
			name:       "object lock fields store retention and legal hold",
			lockBucket: true,
			fields: map[string]string{
				"x-amz-object-lock-mode":              "GOVERNANCE",
				"x-amz-object-lock-retain-until-date": retainUntil,
				"x-amz-object-lock-legal-hold":        "ON",
			},
			wantStatus: http.StatusNoContent,
			check: func(t *testing.T, m *storage.Metadatas, _ *http.Response) {
				if m.ObjectLockMode != "GOVERNANCE" || m.ObjectLockRetainUntilMilli == 0 || !m.ObjectLockLegalHold {
					t.Fatalf("lock mode=%q until=%d hold=%v", m.ObjectLockMode, m.ObjectLockRetainUntilMilli, m.ObjectLockLegalHold)
				}
			},
		},
		{
			name:       "object lock mode without date is rejected",
			lockBucket: true,
			fields:     map[string]string{"x-amz-object-lock-mode": "GOVERNANCE"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidArgument",
		},
		{
			name:       "object lock fields need an object lock bucket",
			fields:     map[string]string{"x-amz-object-lock-legal-hold": "ON"},
			wantStatus: http.StatusBadRequest,
			wantCode:   "InvalidRequest",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			enableMasterKey(t)

			bucketName := "ppf"
			if tc.lockBucket {
				seedObjectLockBucket(t, bucketName)
			} else if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: bucketName}); err != nil {
				t.Fatalf("create bucket: %v", err)
			}

			resp, body := s.postPolicy(t, bucketName, postPolicyForm{key: "obj", fields: tc.fields})
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantCode != "" && !strings.Contains(body, "<Code>"+tc.wantCode+"</Code>") {
				t.Fatalf("body=%s want code %s", body, tc.wantCode)
			}
			if tc.check == nil {
				return
			}

			m, err := object.GetMetadata(bucketName, "obj")
			if err != nil {
				t.Fatalf("metadata: %v", err)
			}
			tc.check(t, m, resp)
		})
	}
}

func TestS3PostPolicyRedirect(t *testing.T) {
	tests := []struct {
		name         string
		field        string
		target       string
		covered      bool
		wantStatus   int
		wantRedirect bool
	}{
		{name: "success_action_redirect returns 303", field: "success_action_redirect", target: "https://app.example.com/done?from=form", covered: true, wantStatus: http.StatusSeeOther, wantRedirect: true},
		{name: "legacy redirect returns 303", field: "redirect", target: "https://app.example.com/done", covered: true, wantStatus: http.StatusSeeOther, wantRedirect: true},
		{name: "redirect not covered by the policy is rejected", field: "success_action_redirect", target: "https://evil.example.com/", wantStatus: http.StatusForbidden},
		{name: "invalid redirect url falls back to the status", field: "success_action_redirect", target: "not a url", covered: true, wantStatus: http.StatusNoContent},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ppr"}); err != nil {
				t.Fatalf("create bucket: %v", err)
			}

			form := postPolicyForm{key: "dir/obj.bin", fields: map[string]string{tc.field: tc.target}}
			if tc.covered {
				form.conditions = []interface{}{map[string]string{tc.field: tc.target}}
			}

			resp, body := s.postPolicy(t, "ppr", form)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if !tc.wantRedirect {
				return
			}

			location, err := url.Parse(resp.Header.Get("Location"))
			if err != nil {
				t.Fatalf("location: %v", err)
			}
			if location.Host != "app.example.com" || location.Path != "/done" {
				t.Fatalf("location=%s", location)
			}

			query := location.Query()
			if query.Get("bucket") != "ppr" || query.Get("key") != "dir/obj.bin" || query.Get("etag") != resp.Header.Get("ETag") || query.Get("etag") == "" {
				t.Fatalf("query=%v etag=%s", query, resp.Header.Get("ETag"))
			}
			if tc.field == "success_action_redirect" && query.Get("from") != "form" {
				t.Fatalf("existing query dropped: %v", query)
			}
		})
	}
}

func TestS3PostPolicyDateMatchesCredentialScope(t *testing.T) {
	now := time.Now().UTC()

	tests := []struct {
		name       string
		amzDate    string
		wantStatus int
		wantCode   string
	}{
		{name: "same day is accepted", amzDate: now.Format("20060102T150405Z"), wantStatus: http.StatusNoContent},
		{name: "other day is rejected", amzDate: now.Add(-48 * time.Hour).Format("20060102T150405Z"), wantStatus: http.StatusBadRequest, wantCode: "InvalidArgument"},
		{name: "malformed date is rejected", amzDate: now.Format(time.RFC1123), wantStatus: http.StatusBadRequest, wantCode: "InvalidArgument"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "ppd"}); err != nil {
				t.Fatalf("create bucket: %v", err)
			}

			resp, body := s.postPolicy(t, "ppd", postPolicyForm{key: "obj", amzDate: tc.amzDate})
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tc.wantStatus, body)
			}
			if tc.wantCode != "" && !strings.Contains(body, "<Code>"+tc.wantCode+"</Code>") {
				t.Fatalf("body=%s want code %s", body, tc.wantCode)
			}
		})
	}
}

func TestS3PostPolicyBucketPolicyReadsFormFields(t *testing.T) {
	denyUnencrypted := `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::postcond/*",` +
		`"Condition":{"StringNotEquals":{"s3:x-amz-server-side-encryption":"AES256"}}}}`

	tests := []struct {
		name       string
		fields     map[string]string
		wantStatus int
	}{
		{name: "form without the encryption field", wantStatus: http.StatusForbidden},
		{name: "form with the encryption field", fields: map[string]string{"x-amz-server-side-encryption": "AES256"}, wantStatus: http.StatusNoContent},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newS3TestServer(t)
			enableMasterKey(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "postcond"}); err != nil {
				t.Fatalf("create bucket: %v", err)
			}
			if status, body := statusOf(t, s.putPolicy(t, "postcond", denyUnencrypted)); status != http.StatusNoContent {
				t.Fatalf("put policy status=%d body=%s", status, body)
			}

			resp, body := s.postPolicy(t, "postcond", postPolicyForm{key: "doc.txt", fields: tt.fields})
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want %d body=%s", resp.StatusCode, tt.wantStatus, body)
			}
		})
	}
}
