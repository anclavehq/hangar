package object

import (
	"bytes"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

func seedObjects(t *testing.T, bucket string, keys []string) {
	t.Helper()
	for _, k := range keys {
		if _, err := PutObject(&PutObjectRequest{Bucket: bucket, Key: k, Body: bytes.NewReader([]byte("v"))}); err != nil {
			t.Fatalf("PutObject(%s/%s): %v", bucket, k, err)
		}
	}
}

func listEntries(res *ListObjectsV2Result) []string {
	out := make([]string, 0, len(res.Objects)+len(res.CommonPrefixes))
	for _, o := range res.Objects {
		out = append(out, o.Key)
	}
	out = append(out, res.CommonPrefixes...)
	return out
}

func listAllPages(t *testing.T, req ListObjectsV2Request) []string {
	t.Helper()

	var all []string
	for page := 0; page < 100; page++ {
		pageReq := req
		res, err := ListObjectsV2(&pageReq)
		if err != nil {
			t.Fatalf("ListObjectsV2 page %d: %v", page, err)
		}

		all = append(all, listEntries(res)...)
		if !res.IsTruncated {
			return all
		}

		req.ContinuationToken = res.NextContinuationToken
	}

	t.Fatal("pagination did not terminate")
	return nil
}

func TestListObjectsV2Pagination(t *testing.T) {
	keys := []string{"a.txt", "dir/one", "dir/two", "dir/sub/three", "logs/1", "logs/2", "z.txt", "zz/deep"}

	tests := []struct {
		name string
		req  ListObjectsV2Request
		want []string
	}{
		{
			name: "all keys one per page",
			req:  ListObjectsV2Request{Bucket: "pg", MaxKeys: 1},
			want: []string{"a.txt", "dir/one", "dir/sub/three", "dir/two", "logs/1", "logs/2", "z.txt", "zz/deep"},
		},
		{
			name: "delimiter groups counted once across pages",
			req:  ListObjectsV2Request{Bucket: "pg", Delimiter: "/", MaxKeys: 1},
			want: []string{"a.txt", "dir/", "logs/", "z.txt", "zz/"},
		},
		{
			name: "prefix with delimiter",
			req:  ListObjectsV2Request{Bucket: "pg", Prefix: "dir/", Delimiter: "/", MaxKeys: 1},
			want: []string{"dir/one", "dir/sub/", "dir/two"},
		},
		{
			name: "start after skips earlier keys",
			req:  ListObjectsV2Request{Bucket: "pg", StartAfter: "dir/two", MaxKeys: 2},
			want: []string{"logs/1", "logs/2", "z.txt", "zz/deep"},
		},
		{
			name: "start after before prefix",
			req:  ListObjectsV2Request{Bucket: "pg", Prefix: "logs/", StartAfter: "a", MaxKeys: 1},
			want: []string{"logs/1", "logs/2"},
		},
		{
			name: "start after equal to common prefix does not repeat it",
			req:  ListObjectsV2Request{Bucket: "pg", Delimiter: "/", StartAfter: "dir/", MaxKeys: 10},
			want: []string{"logs/", "z.txt", "zz/"},
		},
	}

	testutil.SetupServer(t)
	seedObjects(t, "pg", keys)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := listAllPages(t, tc.req)
			sort.Strings(got)

			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
}

func TestListObjectsV2RejectsInvalidContinuationToken(t *testing.T) {
	tests := []struct {
		name  string
		token string
	}{
		{name: "not base64", token: "%%%not-a-token"},
		{name: "invalid utf8", token: EncodeContinuationToken("\xff\xfe")},
	}

	testutil.SetupServer(t)
	seedObjects(t, "tok", []string{"a", "b"})

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ListObjectsV2(&ListObjectsV2Request{Bucket: "tok", ContinuationToken: tc.token})
			if !errors.Is(err, ErrInvalidContinuationToken) {
				t.Fatalf("err=%v want ErrInvalidContinuationToken", err)
			}
		})
	}
}
