package s3

import (
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/auth"
)

func TestAmbiguousSubresourcesCannotChangeTheAuthorizedAction(t *testing.T) {
	f := newIdentityFixture(t)

	everything := []string{"arn:aws:s3:::*", "arn:aws:s3:::*/*"}

	everythingButGet := f.userKey(t, "nogetter", document(
		allow(actions("s3:*"), everything...),
		deny(actions("s3:GetObject", "s3:DeleteObject", "s3:PutObject", "s3:PutLifecycleConfiguration"), everything...),
	))
	partsOnly := f.userKey(t, "partsonly", document(
		allow(actions("s3:ListMultipartUploadParts", "s3:PutObjectTagging", "s3:AbortMultipartUpload"), "arn:aws:s3:::alpha/*"),
	))

	tests := []struct {
		name   string
		key    string
		method string
		path   string
		query  string
	}{
		{"read through an empty uploadId", "partsonly", http.MethodGet, "/alpha/doc.txt", "uploadId="},
		{"delete through an empty uploadId", "partsonly", http.MethodDelete, "/alpha/doc.txt", "uploadId="},
		{"retention through a tagging selector", "partsonly", http.MethodPut, "/alpha/doc.txt", "tagging&retention"},
		{"legal hold through a tagging selector", "partsonly", http.MethodPut, "/alpha/doc.txt", "tagging&legal-hold"},
		{"read an acl through a retention selector", "partsonly", http.MethodGet, "/alpha/doc.txt", "acl&retention"},
		{"initiate an upload through a restore selector", "nogetter", http.MethodPost, "/alpha/doc.txt", "uploads&restore"},
		{"upload a part through a tagging selector", "nogetter", http.MethodPut, "/alpha/doc.txt", "uploadId=U&partNumber=1&tagging"},
		{"complete an upload through a restore selector", "nogetter", http.MethodPost, "/alpha/doc.txt", "uploadId=U&restore"},
		{"read the latest version through an empty versionId", "nogetter", http.MethodGet, "/alpha/doc.txt", "versionId="},
		{"change a bucket through two subresources", "nogetter", http.MethodPut, "/alpha", "lifecycle&tagging"},
	}

	keys := map[string]*auth.S3Key{"nogetter": everythingButGet, "partsonly": partsOnly}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.wantStatus(t, keys[tt.key], http.StatusBadRequest, tt.method, tt.path, tt.query, nil)
		})
	}
}

func TestEverySubresourceActionIsReachableThroughASingleSubresource(t *testing.T) {
	known := map[string]bool{}
	for _, name := range knownBucketSubresources {
		known[name] = true
	}

	for _, actions := range []map[string]string{bucketReadActions, bucketWriteActions, bucketDeleteActions} {
		for name := range actions {
			if !known[name] {
				t.Errorf("%q maps to an action but is not a known bucket subresource, so a request carrying it next to another subresource is not rejected", name)
			}
		}
	}
}
