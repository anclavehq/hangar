package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestS3DeleteObjectsEvaluatesPolicyPerKey(t *testing.T) {
	tests := []struct {
		name        string
		policy      string
		perms       []string
		keys        []string
		wantDeleted []string
		wantDenied  []string
	}{
		{
			name:        "deny on a prefix refuses only the keys under it",
			policy:      `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:DeleteObject","Resource":"arn:aws:s3:::poldel/secret/*"}}`,
			perms:       []string{auth.PermAdmin},
			keys:        []string{"doc.txt", "secret/a.txt"},
			wantDeleted: []string{"doc.txt"},
			wantDenied:  []string{"secret/a.txt"},
		},
		{
			name:        "allow on a prefix grants a key without the delete permission",
			policy:      `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"CALLER"},"Action":"s3:DeleteObject","Resource":"arn:aws:s3:::poldel/secret/*"}}`,
			perms:       []string{auth.PermRead},
			keys:        []string{"doc.txt", "secret/a.txt"},
			wantDeleted: []string{"secret/a.txt"},
			wantDenied:  []string{"doc.txt"},
		},
		{
			name:        "deny on version deletion refuses a versioned key only",
			policy:      `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:DeleteObjectVersion","Resource":"arn:aws:s3:::poldel/*"}}`,
			perms:       []string{auth.PermAdmin},
			keys:        []string{"doc.txt", "secret/a.txt@null"},
			wantDeleted: []string{"doc.txt"},
			wantDenied:  []string{"secret/a.txt"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			seedPolicyBucket(t, s, "poldel")
			if status, body := statusOf(t, s.do(t, http.MethodPut, "/poldel/secret/a.txt", "", []byte("secret"))); status != http.StatusOK {
				t.Fatalf("seed status=%d body=%s", status, body)
			}

			caller, err := auth.CreateS3Key(tc.perms, nil)
			if err != nil {
				t.Fatalf("create key: %v", err)
			}
			doc := strings.ReplaceAll(tc.policy, "CALLER", caller.AccessKeyID)
			if status, body := statusOf(t, s.putPolicy(t, "poldel", doc)); status != http.StatusNoContent {
				t.Fatalf("put policy status=%d body=%s", status, body)
			}

			var objects strings.Builder
			for _, k := range tc.keys {
				key, version, _ := strings.Cut(k, "@")
				objects.WriteString("<Object><Key>" + key + "</Key>")
				if version != "" {
					objects.WriteString("<VersionId>" + version + "</VersionId>")
				}
				objects.WriteString("</Object>")
			}
			body := []byte("<Delete>" + objects.String() + "</Delete>")

			resp := s.as(t, caller, http.MethodPost, "/poldel", "delete=", body)
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d body=%s", resp.StatusCode, raw)
			}

			var out DeleteResult
			if err := xml.Unmarshal(raw, &out); err != nil {
				t.Fatalf("decode: %v body=%s", err, raw)
			}

			var deleted, denied []string
			for _, d := range out.Deleted {
				deleted = append(deleted, d.Key)
			}
			for _, e := range out.Errors {
				if e.Code != "AccessDenied" {
					t.Fatalf("key %s error code=%s want AccessDenied", e.Key, e.Code)
				}
				denied = append(denied, e.Key)
			}
			sort.Strings(deleted)
			sort.Strings(denied)

			if strings.Join(deleted, ",") != strings.Join(tc.wantDeleted, ",") || strings.Join(denied, ",") != strings.Join(tc.wantDenied, ",") {
				t.Fatalf("deleted=%v denied=%v want deleted=%v denied=%v", deleted, denied, tc.wantDeleted, tc.wantDenied)
			}

			for _, k := range tc.wantDenied {
				if status, _ := statusOf(t, s.do(t, http.MethodHead, "/poldel/"+k, "", nil)); status != http.StatusOK {
					t.Fatalf("denied key %s head status=%d want 200", k, status)
				}
			}
		})
	}
}

func TestS3PostPolicyUploadEvaluatesPolicyOnObject(t *testing.T) {
	tests := []struct {
		name       string
		policy     string
		perms      []string
		key        string
		wantStatus int
	}{
		{
			name:       "deny on a prefix refuses an upload under it",
			policy:     `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::polpost/locked/*"}}`,
			perms:      []string{auth.PermAdmin},
			key:        "locked/file.bin",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "deny on a prefix leaves other keys writable",
			policy:     `{"Version":"2012-10-17","Statement":{"Effect":"Deny","Principal":"*","Action":"s3:PutObject","Resource":"arn:aws:s3:::polpost/locked/*"}}`,
			perms:      []string{auth.PermAdmin},
			key:        "open/file.bin",
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "allow on a prefix grants a read-only key",
			policy:     `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"CALLER"},"Action":"s3:PutObject","Resource":"arn:aws:s3:::polpost/drop/*"}}`,
			perms:      []string{auth.PermRead},
			key:        "drop/file.bin",
			wantStatus: http.StatusNoContent,
		},
		{
			name:       "allow on a prefix does not grant other keys",
			policy:     `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Principal":{"AWS":"CALLER"},"Action":"s3:PutObject","Resource":"arn:aws:s3:::polpost/drop/*"}}`,
			perms:      []string{auth.PermRead},
			key:        "other/file.bin",
			wantStatus: http.StatusForbidden,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "polpost"}); err != nil {
				t.Fatalf("create bucket: %v", err)
			}

			caller, err := auth.CreateS3Key(tc.perms, nil)
			if err != nil {
				t.Fatalf("create key: %v", err)
			}
			doc := strings.ReplaceAll(tc.policy, "CALLER", caller.AccessKeyID)
			if status, body := statusOf(t, s.putPolicy(t, "polpost", doc)); status != http.StatusNoContent {
				t.Fatalf("put policy status=%d body=%s", status, body)
			}

			body, contentType := buildPostPolicyForm(t, caller.AccessKeyID, caller.SecretKey, "polpost", tc.key, []byte("hello"))
			req, _ := http.NewRequest(http.MethodPost, s.url+"/polpost", body)
			req.Header.Set("Content-Type", contentType)
			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatalf("post: %v", err)
			}

			if status, raw := statusOf(t, resp); status != tc.wantStatus {
				t.Fatalf("status=%d want %d body=%s", status, tc.wantStatus, raw)
			}
		})
	}
}
