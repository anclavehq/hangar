package s3

import (
	"bytes"
	"encoding/xml"
	"io"
	"net/http"
	"testing"
)

func TestS3CORSPutGetDelete(t *testing.T) {
	s := newS3TestServer(t)

	if r := s.do(t, http.MethodPut, "/corsb", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create bucket: %d", r.StatusCode)
	}

	cfg := CORSConfigurationXML{
		Rules: []CORSRuleXML{{
			AllowedOrigins: []string{"https://app.example.com"},
			AllowedMethods: []string{"GET", "PUT"},
			AllowedHeaders: []string{"*"},
			ExposeHeaders:  []string{"ETag"},
			MaxAgeSeconds:  60,
		}},
	}
	body, _ := xml.Marshal(cfg)

	resp := s.do(t, http.MethodPut, "/corsb", "cors=", body)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("put cors: %d %s", resp.StatusCode, b)
	}
	resp.Body.Close()

	resp = s.do(t, http.MethodGet, "/corsb", "cors=", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get cors: %d", resp.StatusCode)
	}
	var got CORSConfigurationXML
	if err := xml.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	resp.Body.Close()
	if len(got.Rules) != 1 || got.Rules[0].MaxAgeSeconds != 60 {
		t.Fatalf("unexpected cors: %+v", got)
	}

	resp = s.do(t, http.MethodDelete, "/corsb", "cors=", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete cors: %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp = s.do(t, http.MethodGet, "/corsb", "cors=", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("get cors after delete: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func putTestCORS(t *testing.T, s *s3TestServer, name string, rules ...CORSRuleXML) {
	t.Helper()

	if r := s.do(t, http.MethodPut, "/"+name, "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create bucket: %d", r.StatusCode)
	}

	body, err := xml.Marshal(CORSConfigurationXML{Rules: rules})
	if err != nil {
		t.Fatal(err)
	}

	if r := s.do(t, http.MethodPut, "/"+name, "cors=", body); r.StatusCode != http.StatusOK {
		t.Fatalf("put cors: %d", r.StatusCode)
	}
}

func sendPreflight(t *testing.T, s *s3TestServer, path string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()

	req, err := http.NewRequest(http.MethodOptions, s.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, body
}

func TestS3CORSPreflight(t *testing.T) {
	s := newS3TestServer(t)

	putTestCORS(t, s, "corsp", CORSRuleXML{
		AllowedOrigins: []string{"https://app.example.com"},
		AllowedMethods: []string{"PUT"},
		AllowedHeaders: []string{"x-amz-*"},
		ExposeHeaders:  []string{"ETag", "x-amz-request-id"},
		MaxAgeSeconds:  600,
	})
	putTestCORS(t, s, "corsw", CORSRuleXML{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET"},
	})
	if r := s.do(t, http.MethodPut, "/corsnone", "", nil); r.StatusCode != http.StatusOK {
		t.Fatalf("create bucket: %d", r.StatusCode)
	}

	const appOrigin = "https://app.example.com"

	tests := []struct {
		name        string
		path        string
		headers     map[string]string
		wantStatus  int
		wantCode    string
		wantMessage string
		wantHeaders map[string]string
	}{
		{
			name:       "allowed-specific-origin",
			path:       "/corsp/obj",
			headers:    map[string]string{"Origin": appOrigin, "Access-Control-Request-Method": "PUT", "Access-Control-Request-Headers": "x-amz-meta-foo"},
			wantStatus: http.StatusOK,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":      appOrigin,
				"Access-Control-Allow-Credentials": "true",
				"Access-Control-Allow-Methods":     "PUT",
				"Access-Control-Allow-Headers":     "x-amz-meta-foo",
				"Access-Control-Expose-Headers":    "ETag, x-amz-request-id",
				"Access-Control-Max-Age":           "600",
				"Vary":                             corsVary,
			},
		},
		{
			name:       "allowed-without-request-headers",
			path:       "/corsp",
			headers:    map[string]string{"Origin": appOrigin, "Access-Control-Request-Method": "PUT"},
			wantStatus: http.StatusOK,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":  appOrigin,
				"Access-Control-Allow-Headers": "",
			},
		},
		{
			name:       "allowed-wildcard-origin",
			path:       "/corsw/obj",
			headers:    map[string]string{"Origin": "https://foo.bar", "Access-Control-Request-Method": "GET"},
			wantStatus: http.StatusOK,
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":      "*",
				"Access-Control-Allow-Credentials": "",
				"Vary":                             corsVary,
			},
		},
		{
			name:        "wrong-origin",
			path:        "/corsp",
			headers:     map[string]string{"Origin": "https://evil.com", "Access-Control-Request-Method": "PUT"},
			wantStatus:  http.StatusForbidden,
			wantCode:    "AccessForbidden",
			wantMessage: corsNotAllowedMessage,
		},
		{
			name:        "wrong-method",
			path:        "/corsp",
			headers:     map[string]string{"Origin": appOrigin, "Access-Control-Request-Method": "DELETE"},
			wantStatus:  http.StatusForbidden,
			wantCode:    "AccessForbidden",
			wantMessage: corsNotAllowedMessage,
		},
		{
			name:        "header-not-allowed",
			path:        "/corsp",
			headers:     map[string]string{"Origin": appOrigin, "Access-Control-Request-Method": "PUT", "Access-Control-Request-Headers": "authorization"},
			wantStatus:  http.StatusForbidden,
			wantCode:    "AccessForbidden",
			wantMessage: corsNotAllowedMessage,
		},
		{
			name:        "cors-not-enabled",
			path:        "/corsnone",
			headers:     map[string]string{"Origin": appOrigin, "Access-Control-Request-Method": "PUT"},
			wantStatus:  http.StatusForbidden,
			wantCode:    "AccessForbidden",
			wantMessage: corsNotEnabledMessage,
		},
		{
			name:        "bucket-not-found",
			path:        "/corsmissing",
			headers:     map[string]string{"Origin": appOrigin, "Access-Control-Request-Method": "PUT"},
			wantStatus:  http.StatusForbidden,
			wantCode:    "AccessForbidden",
			wantMessage: corsBucketNotFoundMessage,
		},
		{
			name:        "missing-origin",
			path:        "/corsp",
			headers:     map[string]string{"Access-Control-Request-Method": "PUT"},
			wantStatus:  http.StatusBadRequest,
			wantCode:    "BadRequest",
			wantMessage: corsMissingOriginMessage,
		},
		{
			name:        "missing-method",
			path:        "/corsp",
			headers:     map[string]string{"Origin": appOrigin},
			wantStatus:  http.StatusBadRequest,
			wantCode:    "BadRequest",
			wantMessage: corsInvalidMethodMessage + "null",
		},
		{
			name:        "invalid-method",
			path:        "/corsp",
			headers:     map[string]string{"Origin": appOrigin, "Access-Control-Request-Method": "PATCH"},
			wantStatus:  http.StatusBadRequest,
			wantCode:    "BadRequest",
			wantMessage: corsInvalidMethodMessage + "PATCH",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, body := sendPreflight(t, s, tt.path, tt.headers)

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", resp.StatusCode, tt.wantStatus, body)
			}

			for k, want := range tt.wantHeaders {
				if got := resp.Header.Get(k); got != want {
					t.Fatalf("%s=%q want %q", k, got, want)
				}
			}

			if tt.wantCode == "" {
				return
			}

			var got ErrorXML
			if err := xml.Unmarshal(body, &got); err != nil {
				t.Fatalf("decode error body %q: %v", body, err)
			}
			if got.Code != tt.wantCode || got.Message != tt.wantMessage {
				t.Fatalf("error=%s %q want %s %q", got.Code, got.Message, tt.wantCode, tt.wantMessage)
			}
		})
	}
}

func TestS3CORSResponseHeaders(t *testing.T) {
	s := newS3TestServer(t)

	putTestCORS(t, s, "corse", CORSRuleXML{
		AllowedOrigins: []string{"*"},
		AllowedMethods: []string{"GET"},
		AllowedHeaders: []string{"*"},
		ExposeHeaders:  []string{"ETag"},
		MaxAgeSeconds:  300,
	})
	putTestCORS(t, s, "corsc", CORSRuleXML{
		AllowedOrigins: []string{"https://*.example.com"},
		AllowedMethods: []string{"GET"},
		ExposeHeaders:  []string{"ETag"},
	})

	for _, name := range []string{"corse", "corsc"} {
		if r := s.do(t, http.MethodPut, "/"+name+"/k", "", []byte("hi")); r.StatusCode != http.StatusOK {
			t.Fatalf("put obj: %d", r.StatusCode)
		}
	}

	tests := []struct {
		name        string
		path        string
		origin      string
		wantHeaders map[string]string
	}{
		{
			name:   "wildcard-origin",
			path:   "/corse/k",
			origin: "https://foo.bar",
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":      "*",
				"Access-Control-Allow-Credentials": "",
				"Access-Control-Allow-Methods":     "GET",
				"Access-Control-Allow-Headers":     "",
				"Access-Control-Expose-Headers":    "ETag",
				"Access-Control-Max-Age":           "300",
				"Vary":                             corsVary,
			},
		},
		{
			name:   "specific-origin",
			path:   "/corsc/k",
			origin: "https://app.example.com",
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":      "https://app.example.com",
				"Access-Control-Allow-Credentials": "true",
				"Access-Control-Expose-Headers":    "ETag",
				"Access-Control-Max-Age":           "",
				"Vary":                             corsVary,
			},
		},
		{
			name:   "unmatched-origin",
			path:   "/corsc/k",
			origin: "https://evil.com",
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin":      "",
				"Access-Control-Allow-Credentials": "",
				"Vary":                             "",
			},
		},
		{
			name: "no-origin",
			path: "/corsc/k",
			wantHeaders: map[string]string{
				"Access-Control-Allow-Origin": "",
				"Vary":                        "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := s.sign(t, http.MethodGet, tt.path, "", nil)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}

			resp, err := s.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("get obj: %d", resp.StatusCode)
			}

			for k, want := range tt.wantHeaders {
				if got := resp.Header.Get(k); got != want {
					t.Fatalf("%s=%q want %q", k, got, want)
				}
			}

			got, _ := io.ReadAll(resp.Body)
			if !bytes.Equal(got, []byte("hi")) {
				t.Fatalf("body=%q", got)
			}
		})
	}
}
