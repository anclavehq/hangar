package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

type websiteRequest struct {
	method  string
	path    string
	headers map[string]string
}

type websiteResponse struct {
	status   int
	body     string
	location string
}

func anonymousWebsiteRequest(t *testing.T, s *s3TestServer, req websiteRequest) (*http.Response, string) {
	t.Helper()

	httpReq, err := http.NewRequest(req.method, s.url+req.path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range req.headers {
		httpReq.Header.Set(k, v)
	}

	client := &http.Client{
		Transport:     s.client.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		t.Fatalf("%s %s: %v", req.method, req.path, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

func setupWebsiteBucket(t *testing.T, s *s3TestServer, cfg *bucket.WebsiteConfig, objects map[string]map[string]string) {
	t.Helper()

	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "site", Public: true}); err != nil {
		t.Fatalf("bucket: %v", err)
	}
	if err := bucket.PutWebsite("site", cfg); err != nil {
		t.Fatalf("put website: %v", err)
	}

	for key, headers := range objects {
		resp := doWithHeaders(t, s, http.MethodPut, "/site/"+key, "", []byte("<"+key+">"), headers)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("put %s: %d", key, resp.StatusCode)
		}
	}
}

func assertWebsiteResponse(t *testing.T, s *s3TestServer, req websiteRequest, want websiteResponse) {
	t.Helper()

	resp, body := anonymousWebsiteRequest(t, s, req)
	if resp.StatusCode != want.status {
		t.Fatalf("status=%d want %d (body=%q location=%q)", resp.StatusCode, want.status, body, resp.Header.Get("Location"))
	}
	if want.body != "" && body != want.body {
		t.Fatalf("body=%q want %q", body, want.body)
	}
	if got := resp.Header.Get("Location"); got != want.location {
		t.Fatalf("Location=%q want %q", got, want.location)
	}
}

func TestS3WebsiteServesDocuments(t *testing.T) {
	s := newS3TestServer(t)
	setupWebsiteBucket(t, s, &bucket.WebsiteConfig{IndexDocument: "index.html", ErrorDocument: "error.html"}, map[string]map[string]string{
		"index.html":      nil,
		"error.html":      nil,
		"docs/index.html": {"Cache-Control": "max-age=60"},
		"about.html":      {redirectHeader: "/new.html"},
		"external.html":   {redirectHeader: "https://example.com/x"},
	})

	tests := []struct {
		name string
		req  websiteRequest
		want websiteResponse
	}{
		{name: "bucket root serves the index", req: websiteRequest{method: http.MethodGet, path: "/site"}, want: websiteResponse{status: http.StatusOK, body: "<index.html>"}},
		{name: "folder serves its index", req: websiteRequest{method: http.MethodGet, path: "/site/docs/"}, want: websiteResponse{status: http.StatusOK, body: "<docs/index.html>"}},
		{name: "folder without slash redirects", req: websiteRequest{method: http.MethodGet, path: "/site/docs"}, want: websiteResponse{status: http.StatusFound, location: "/site/docs/"}},
		{name: "missing key serves the error document", req: websiteRequest{method: http.MethodGet, path: "/site/missing"}, want: websiteResponse{status: http.StatusNotFound, body: "<error.html>"}},
		{name: "object redirect to a path", req: websiteRequest{method: http.MethodGet, path: "/site/about.html"}, want: websiteResponse{status: http.StatusMovedPermanently, location: "/site/new.html"}},
		{name: "object redirect to a url", req: websiteRequest{method: http.MethodHead, path: "/site/external.html"}, want: websiteResponse{status: http.StatusMovedPermanently, location: "https://example.com/x"}},
		{name: "range on an index document", req: websiteRequest{method: http.MethodGet, path: "/site/docs/", headers: map[string]string{"Range": "bytes=1-4"}}, want: websiteResponse{status: http.StatusPartialContent, body: "docs"}},
		{name: "head resolves the bucket index", req: websiteRequest{method: http.MethodHead, path: "/site"}, want: websiteResponse{status: http.StatusOK}},
		{name: "head resolves a folder index", req: websiteRequest{method: http.MethodHead, path: "/site/docs/"}, want: websiteResponse{status: http.StatusOK}},
		{name: "head on a missing key", req: websiteRequest{method: http.MethodHead, path: "/site/missing"}, want: websiteResponse{status: http.StatusNotFound}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertWebsiteResponse(t, s, tc.req, tc.want)
		})
	}
}

func TestS3WebsiteDocumentsUseObjectReadPath(t *testing.T) {
	s := newS3TestServer(t)
	setupWebsiteBucket(t, s, &bucket.WebsiteConfig{IndexDocument: "index.html"}, map[string]map[string]string{
		"docs/index.html": {"Cache-Control": "max-age=60"},
	})

	resp, _ := anonymousWebsiteRequest(t, s, websiteRequest{method: http.MethodHead, path: "/site/docs/"})
	etag := resp.Header.Get("ETag")

	tests := []struct {
		name             string
		req              websiteRequest
		wantStatus       int
		wantCacheControl string
		wantLength       string
	}{
		{name: "stored cache control", req: websiteRequest{method: http.MethodGet, path: "/site/docs/"}, wantStatus: http.StatusOK, wantCacheControl: "max-age=60"},
		{name: "head content length", req: websiteRequest{method: http.MethodHead, path: "/site/docs/"}, wantStatus: http.StatusOK, wantCacheControl: "max-age=60", wantLength: "17"},
		{name: "if-none-match", req: websiteRequest{method: http.MethodGet, path: "/site/docs/", headers: map[string]string{"If-None-Match": etag}}, wantStatus: http.StatusNotModified},
		{name: "if-match failure", req: websiteRequest{method: http.MethodGet, path: "/site/docs/", headers: map[string]string{"If-Match": `"other"`}}, wantStatus: http.StatusPreconditionFailed},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, _ := anonymousWebsiteRequest(t, s, tc.req)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d want %d", resp.StatusCode, tc.wantStatus)
			}
			if tc.wantCacheControl != "" && resp.Header.Get("Cache-Control") != tc.wantCacheControl {
				t.Fatalf("Cache-Control=%q want %q", resp.Header.Get("Cache-Control"), tc.wantCacheControl)
			}
			if tc.wantLength != "" && resp.Header.Get("Content-Length") != tc.wantLength {
				t.Fatalf("Content-Length=%q want %q", resp.Header.Get("Content-Length"), tc.wantLength)
			}
		})
	}
}

func TestS3WebsiteAuthenticatedRequestsIgnoreRedirects(t *testing.T) {
	s := newS3TestServer(t)
	setupWebsiteBucket(t, s, &bucket.WebsiteConfig{IndexDocument: "index.html"}, map[string]map[string]string{
		"about.html": {redirectHeader: "/new.html"},
	})

	resp := s.do(t, http.MethodGet, "/site/about.html", "", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK || string(body) != "<about.html>" {
		t.Fatalf("status=%d body=%q; want the object itself", resp.StatusCode, body)
	}
}

func TestS3WebsiteRoutingRules(t *testing.T) {
	newPrefix := "new/"
	spaPrefix := "spa/"
	cfg := &bucket.WebsiteConfig{
		IndexDocument: "index.html",
		RoutingRules: []bucket.WebsiteRoutingRule{
			{Condition: &bucket.WebsiteCondition{KeyPrefixEquals: "old/"}, Redirect: bucket.WebsiteRedirect{ReplaceKeyPrefixWith: &newPrefix}},
			{Condition: &bucket.WebsiteCondition{KeyPrefixEquals: "gone/"}, Redirect: bucket.WebsiteRedirect{ReplaceKeyWith: "index.html", HTTPRedirectCode: "302"}},
			{Condition: &bucket.WebsiteCondition{KeyPrefixEquals: "app/", HTTPErrorCodeReturnedEquals: "404"}, Redirect: bucket.WebsiteRedirect{HostName: "example.com", Protocol: "https", ReplaceKeyPrefixWith: &spaPrefix}},
		},
	}

	s := newS3TestServer(t)
	setupWebsiteBucket(t, s, cfg, map[string]map[string]string{
		"index.html":       nil,
		"app/present.html": nil,
	})

	tests := []struct {
		name string
		req  websiteRequest
		want websiteResponse
	}{
		{name: "prefix replacement on the same host", req: websiteRequest{method: http.MethodGet, path: "/site/old/a.html"}, want: websiteResponse{status: http.StatusMovedPermanently, location: "http://" + s.host + "/site/new/a.html"}},
		{name: "key replacement with a custom code", req: websiteRequest{method: http.MethodGet, path: "/site/gone/x"}, want: websiteResponse{status: http.StatusFound, location: "http://" + s.host + "/site/index.html"}},
		{name: "error rule on a missing key", req: websiteRequest{method: http.MethodGet, path: "/site/app/missing"}, want: websiteResponse{status: http.StatusMovedPermanently, location: "https://example.com/spa/missing"}},
		{name: "error rule skips existing keys", req: websiteRequest{method: http.MethodGet, path: "/site/app/present.html"}, want: websiteResponse{status: http.StatusOK, body: "<app/present.html>"}},
		{name: "no matching rule", req: websiteRequest{method: http.MethodGet, path: "/site/other"}, want: websiteResponse{status: http.StatusNotFound}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertWebsiteResponse(t, s, tc.req, tc.want)
		})
	}
}

func TestS3WebsiteRedirectAllRequests(t *testing.T) {
	s := newS3TestServer(t)
	setupWebsiteBucket(t, s, &bucket.WebsiteConfig{RedirectAllRequestsTo: &bucket.WebsiteRedirectAll{HostName: "example.org", Protocol: "https"}}, map[string]map[string]string{
		"a/b.html": nil,
	})

	tests := []struct {
		name string
		req  websiteRequest
		want websiteResponse
	}{
		{name: "bucket root", req: websiteRequest{method: http.MethodGet, path: "/site"}, want: websiteResponse{status: http.StatusMovedPermanently, location: "https://example.org/"}},
		{name: "existing key", req: websiteRequest{method: http.MethodGet, path: "/site/a/b.html"}, want: websiteResponse{status: http.StatusMovedPermanently, location: "https://example.org/a/b.html"}},
		{name: "head", req: websiteRequest{method: http.MethodHead, path: "/site/missing"}, want: websiteResponse{status: http.StatusMovedPermanently, location: "https://example.org/missing"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assertWebsiteResponse(t, s, tc.req, tc.want)
		})
	}
}

func TestS3PutBucketWebsiteValidation(t *testing.T) {
	const ns = `<WebsiteConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`

	tests := []struct {
		name     string
		body     string
		wantCode string
	}{
		{name: "redirect all with an index", body: ns + `<RedirectAllRequestsTo><HostName>a.com</HostName></RedirectAllRequestsTo><IndexDocument><Suffix>index.html</Suffix></IndexDocument></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "redirect all without host", body: ns + `<RedirectAllRequestsTo><Protocol>https</Protocol></RedirectAllRequestsTo></WebsiteConfiguration>`, wantCode: "MalformedXML"},
		{name: "redirect all with a bad protocol", body: ns + `<RedirectAllRequestsTo><HostName>a.com</HostName><Protocol>ftp</Protocol></RedirectAllRequestsTo></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "no index and no redirect", body: ns + `<ErrorDocument><Key>e.html</Key></ErrorDocument></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "index suffix with a slash", body: ns + `<IndexDocument><Suffix>a/index.html</Suffix></IndexDocument></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "rule without redirect", body: ns + `<IndexDocument><Suffix>index.html</Suffix></IndexDocument><RoutingRules><RoutingRule><Condition><KeyPrefixEquals>a/</KeyPrefixEquals></Condition></RoutingRule></RoutingRules></WebsiteConfiguration>`, wantCode: "MalformedXML"},
		{name: "empty redirect", body: ns + `<IndexDocument><Suffix>index.html</Suffix></IndexDocument><RoutingRules><RoutingRule><Redirect></Redirect></RoutingRule></RoutingRules></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "both key replacements", body: ns + `<IndexDocument><Suffix>index.html</Suffix></IndexDocument><RoutingRules><RoutingRule><Redirect><ReplaceKeyPrefixWith>a/</ReplaceKeyPrefixWith><ReplaceKeyWith>b</ReplaceKeyWith></Redirect></RoutingRule></RoutingRules></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "non redirect code", body: ns + `<IndexDocument><Suffix>index.html</Suffix></IndexDocument><RoutingRules><RoutingRule><Redirect><HttpRedirectCode>200</HttpRedirectCode></Redirect></RoutingRule></RoutingRules></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "non error condition code", body: ns + `<IndexDocument><Suffix>index.html</Suffix></IndexDocument><RoutingRules><RoutingRule><Condition><HttpErrorCodeReturnedEquals>200</HttpErrorCodeReturnedEquals></Condition><Redirect><HostName>a.com</HostName></Redirect></RoutingRule></RoutingRules></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "empty condition", body: ns + `<IndexDocument><Suffix>index.html</Suffix></IndexDocument><RoutingRules><RoutingRule><Condition></Condition><Redirect><HostName>a.com</HostName></Redirect></RoutingRule></RoutingRules></WebsiteConfiguration>`, wantCode: "InvalidArgument"},
		{name: "not xml", body: "nope", wantCode: "MalformedXML"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "webv"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}

			resp := s.do(t, http.MethodPut, "/webv", "website=", []byte(tc.body))
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "<Code>"+tc.wantCode+"</Code>") {
				t.Fatalf("status=%d body=%s; want 400 %s", resp.StatusCode, body, tc.wantCode)
			}
		})
	}
}

func TestS3BucketWebsiteRoundTripsRedirects(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "redirect all", body: `<WebsiteConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><RedirectAllRequestsTo><HostName>example.org</HostName><Protocol>https</Protocol></RedirectAllRequestsTo></WebsiteConfiguration>`},
		{name: "routing rules", body: `<WebsiteConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><IndexDocument><Suffix>index.html</Suffix></IndexDocument><RoutingRules><RoutingRule><Condition><KeyPrefixEquals>old/</KeyPrefixEquals><HttpErrorCodeReturnedEquals>404</HttpErrorCodeReturnedEquals></Condition><Redirect><Protocol>https</Protocol><HostName>example.org</HostName><ReplaceKeyPrefixWith></ReplaceKeyPrefixWith><HttpRedirectCode>307</HttpRedirectCode></Redirect></RoutingRule><RoutingRule><Redirect><ReplaceKeyWith>index.html</ReplaceKeyWith></Redirect></RoutingRule></RoutingRules></WebsiteConfiguration>`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newS3TestServer(t)
			if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "webr"}); err != nil {
				t.Fatalf("bucket: %v", err)
			}

			resp := s.do(t, http.MethodPut, "/webr", "website=", []byte(tc.body))
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("put: %d", resp.StatusCode)
			}

			resp = s.do(t, http.MethodGet, "/webr", "website=", nil)
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()

			var want, have WebsiteConfigurationXML
			if err := xml.Unmarshal([]byte(tc.body), &want); err != nil {
				t.Fatalf("decode sent: %v", err)
			}
			if err := xml.Unmarshal(got, &have); err != nil {
				t.Fatalf("decode returned: %v (%s)", err, got)
			}

			wantXML, _ := xml.Marshal(want)
			haveXML, _ := xml.Marshal(have)
			if string(wantXML) != string(haveXML) {
				t.Fatalf("returned config differs:\n got %s\nwant %s", haveXML, wantXML)
			}
		})
	}
}
