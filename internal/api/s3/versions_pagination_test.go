package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/storage"
)

func versionPageLabels(p versionListPage) []string {
	out := make([]string, 0, len(p.entries))
	for _, e := range p.entries {
		if e.commonPrefix != "" {
			out = append(out, "prefix:"+e.commonPrefix)
			continue
		}
		label := e.key + "@" + e.versionID
		if e.isLatest {
			label += "*"
		}
		out = append(out, label)
	}
	return out
}

func listAllVersionPages(t *testing.T, heads map[string]*storage.Metadatas, versions []*storage.Metadatas, q versionListQuery) [][]string {
	t.Helper()

	var pages [][]string
	for i := 0; i < 50; i++ {
		page := paginateVersions(heads, versions, q)
		pages = append(pages, versionPageLabels(page))
		if !page.isTruncated {
			return pages
		}
		q.keyMarker = page.nextKeyMarker
		q.versionIDMarker = page.nextVersionIDMarker
	}

	t.Fatal("version pagination did not terminate")
	return nil
}

func TestPaginateVersions(t *testing.T) {
	versions := []*storage.Metadatas{
		{Key: "a.txt", VersionID: "100-1", CreatedAt: 10},
		{Key: "a.txt", VersionID: "100-3", CreatedAt: 10},
		{Key: "a.txt", VersionID: "100-2", CreatedAt: 10},
		{Key: "dir/x", VersionID: "200-1", CreatedAt: 20},
		{Key: "dir/y", VersionID: "200-2", CreatedAt: 20},
		{Key: "dir/z", VersionID: "200-3", CreatedAt: 20},
	}
	heads := map[string]*storage.Metadatas{
		"a.txt":   {Key: "a.txt", VersionID: "100-3", CreatedAt: 10},
		"dir/x":   {Key: "dir/x", VersionID: "200-1", CreatedAt: 20},
		"dir/y":   {Key: "dir/y", VersionID: "200-2", CreatedAt: 20},
		"dir/z":   {Key: "dir/z", VersionID: "200-3", CreatedAt: 20},
		"old.txt": {Key: "old.txt", CreatedAt: 5},
	}

	tests := []struct {
		name string
		q    versionListQuery
		want [][]string
	}{
		{
			name: "equal timestamps ordered by version id",
			q:    versionListQuery{prefix: "a", maxKeys: 1000},
			want: [][]string{{"a.txt@100-3*", "a.txt@100-2", "a.txt@100-1"}},
		},
		{
			name: "object written before versioning listed as null",
			q:    versionListQuery{prefix: "old", maxKeys: 1000},
			want: [][]string{{"old.txt@null*"}},
		},
		{
			name: "common prefixes count against max keys and are not repeated",
			q:    versionListQuery{delimiter: "/", maxKeys: 2},
			want: [][]string{
				{"a.txt@100-3*", "a.txt@100-2"},
				{"a.txt@100-1", "prefix:dir/"},
				{"old.txt@null*"},
			},
		},
		{
			name: "single entry pages walk every version once",
			q:    versionListQuery{prefix: "dir/", maxKeys: 1},
			want: [][]string{{"dir/x@200-1*"}, {"dir/y@200-2*"}, {"dir/z@200-3*"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := listAllVersionPages(t, heads, versions, tc.q)
			if len(got) != len(tc.want) {
				t.Fatalf("pages=%v want %v", got, tc.want)
			}
			for i := range got {
				if strings.Join(got[i], ",") != strings.Join(tc.want[i], ",") {
					t.Fatalf("page %d = %v want %v (all pages %v)", i, got[i], tc.want[i], got)
				}
			}
		})
	}
}

func TestS3ListObjectVersionsIncludesPreVersioningObject(t *testing.T) {
	s := newS3TestServer(t)
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "prever"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	resp := s.do(t, http.MethodPut, "/prever/legacy.txt", "", []byte("before versioning"))
	resp.Body.Close()

	resp = s.do(t, http.MethodPut, "/prever", "versioning=", []byte(`<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>`))
	resp.Body.Close()

	resp = s.do(t, http.MethodPut, "/prever/fresh.txt", "", []byte("after versioning"))
	resp.Body.Close()

	resp = s.do(t, http.MethodGet, "/prever", "versions=", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}

	var out ListVersionsResult
	if err := xml.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}

	got := map[string]ObjectVersionXML{}
	for _, v := range out.Versions {
		got[v.Key] = v
	}

	legacy, ok := got["legacy.txt"]
	if !ok {
		t.Fatalf("pre-versioning object missing from listing: %s", body)
	}
	if legacy.VersionID != "null" || !legacy.IsLatest {
		t.Fatalf("legacy version=%q latest=%v want null/true", legacy.VersionID, legacy.IsLatest)
	}
	if fresh, ok := got["fresh.txt"]; !ok || fresh.VersionID == "null" {
		t.Fatalf("versioned object listing wrong: %+v", fresh)
	}
}
