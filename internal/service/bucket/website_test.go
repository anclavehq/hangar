package bucket

import (
	"errors"
	"testing"

	"github.com/anclavehq/hangar/internal/testutil"
)

func strPtr(s string) *string {
	return &s
}

func TestValidateWebsite(t *testing.T) {
	tooMany := make([]WebsiteRoutingRule, maxWebsiteRoutingRules+1)
	for i := range tooMany {
		tooMany[i] = WebsiteRoutingRule{Redirect: WebsiteRedirect{HostName: "a.com"}}
	}

	tests := []struct {
		name    string
		cfg     WebsiteConfig
		wantErr bool
	}{
		{name: "index only", cfg: WebsiteConfig{IndexDocument: "index.html"}},
		{name: "redirect all", cfg: WebsiteConfig{RedirectAllRequestsTo: &WebsiteRedirectAll{HostName: "a.com", Protocol: "https"}}},
		{name: "rule with empty prefix replacement", cfg: WebsiteConfig{IndexDocument: "index.html", RoutingRules: []WebsiteRoutingRule{
			{Condition: &WebsiteCondition{KeyPrefixEquals: "a/"}, Redirect: WebsiteRedirect{ReplaceKeyPrefixWith: strPtr("")}},
		}}},
		{name: "missing index", cfg: WebsiteConfig{}, wantErr: true},
		{name: "index with slash", cfg: WebsiteConfig{IndexDocument: "a/index.html"}, wantErr: true},
		{name: "redirect all mixed with index", cfg: WebsiteConfig{IndexDocument: "index.html", RedirectAllRequestsTo: &WebsiteRedirectAll{HostName: "a.com"}}, wantErr: true},
		{name: "redirect all without host", cfg: WebsiteConfig{RedirectAllRequestsTo: &WebsiteRedirectAll{}}, wantErr: true},
		{name: "redirect all bad protocol", cfg: WebsiteConfig{RedirectAllRequestsTo: &WebsiteRedirectAll{HostName: "a.com", Protocol: "ftp"}}, wantErr: true},
		{name: "too many rules", cfg: WebsiteConfig{IndexDocument: "index.html", RoutingRules: tooMany}, wantErr: true},
		{name: "empty redirect", cfg: WebsiteConfig{IndexDocument: "index.html", RoutingRules: []WebsiteRoutingRule{{}}}, wantErr: true},
		{name: "empty condition", cfg: WebsiteConfig{IndexDocument: "index.html", RoutingRules: []WebsiteRoutingRule{
			{Condition: &WebsiteCondition{}, Redirect: WebsiteRedirect{HostName: "a.com"}},
		}}, wantErr: true},
		{name: "both replacements", cfg: WebsiteConfig{IndexDocument: "index.html", RoutingRules: []WebsiteRoutingRule{
			{Redirect: WebsiteRedirect{ReplaceKeyPrefixWith: strPtr("a/"), ReplaceKeyWith: "b"}},
		}}, wantErr: true},
		{name: "redirect code 300", cfg: WebsiteConfig{IndexDocument: "index.html", RoutingRules: []WebsiteRoutingRule{
			{Redirect: WebsiteRedirect{HTTPRedirectCode: "300"}},
		}}, wantErr: true},
		{name: "error code 302", cfg: WebsiteConfig{IndexDocument: "index.html", RoutingRules: []WebsiteRoutingRule{
			{Condition: &WebsiteCondition{HTTPErrorCodeReturnedEquals: "302"}, Redirect: WebsiteRedirect{HostName: "a.com"}},
		}}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateWebsite(&tc.cfg)
			if tc.wantErr != (err != nil) {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, ErrInvalidWebsite) {
				t.Fatalf("err=%v does not wrap ErrInvalidWebsite", err)
			}
		})
	}
}

func TestWebsiteRoutingRuleMatching(t *testing.T) {
	cfg := WebsiteConfig{
		IndexDocument: "index.html",
		RoutingRules: []WebsiteRoutingRule{
			{Condition: &WebsiteCondition{KeyPrefixEquals: "docs/", HTTPErrorCodeReturnedEquals: "404"}, Redirect: WebsiteRedirect{ReplaceKeyPrefixWith: strPtr("archive/")}},
			{Condition: &WebsiteCondition{KeyPrefixEquals: "old/"}, Redirect: WebsiteRedirect{ReplaceKeyPrefixWith: strPtr("")}},
			{Condition: &WebsiteCondition{KeyPrefixEquals: "page"}, Redirect: WebsiteRedirect{ReplaceKeyWith: "index.html", HTTPRedirectCode: "307"}},
			{Condition: &WebsiteCondition{HTTPErrorCodeReturnedEquals: "404"}, Redirect: WebsiteRedirect{HostName: "fallback.example"}},
		},
	}

	tests := []struct {
		name       string
		key        string
		status     int
		wantTarget string
		wantCode   int
		wantNone   bool
	}{
		{name: "prefix stripped before lookup", key: "old/a.html", wantTarget: "a.html", wantCode: 301},
		{name: "key replaced before lookup", key: "page1", wantTarget: "index.html", wantCode: 307},
		{name: "error rule ignored before lookup", key: "docs/a", wantNone: true},
		{name: "error rule on 404 with prefix", key: "docs/a", status: 404, wantTarget: "archive/a", wantCode: 301},
		{name: "catch-all error rule", key: "other", status: 404, wantTarget: "other", wantCode: 301},
		{name: "error rule for another status", key: "docs/a", status: 500, wantNone: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var rule *WebsiteRoutingRule
			if tc.status == 0 {
				rule = cfg.RuleForKey(tc.key)
			} else {
				rule = cfg.RuleForError(tc.key, tc.status)
			}

			if tc.wantNone {
				if rule != nil {
					t.Fatalf("matched %+v, want no rule", rule)
				}
				return
			}
			if rule == nil {
				t.Fatalf("no rule matched")
			}
			if got := rule.TargetKey(tc.key); got != tc.wantTarget {
				t.Fatalf("target=%q want %q", got, tc.wantTarget)
			}
			if got := rule.StatusCode(); got != tc.wantCode {
				t.Fatalf("code=%d want %d", got, tc.wantCode)
			}
		})
	}
}

func TestGetWebsiteSeesConfigAfterCachedMiss(t *testing.T) {
	testutil.SetupServer(t)
	if _, err := CreateBucket(&CreateBucketRequest{Name: "webcache"}); err != nil {
		t.Fatalf("bucket: %v", err)
	}

	steps := []struct {
		name   string
		apply  func() error
		wantOK bool
	}{
		{name: "initial miss", apply: func() error { return nil }},
		{name: "after put", apply: func() error {
			return PutWebsite("webcache", &WebsiteConfig{IndexDocument: "index.html"})
		}, wantOK: true},
		{name: "after delete", apply: func() error { return DeleteWebsite("webcache") }},
	}

	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			if err := step.apply(); err != nil {
				t.Fatalf("apply: %v", err)
			}

			cfg, err := GetWebsite("webcache")
			if !step.wantOK {
				if !errors.Is(err, ErrWebsiteNotFound) {
					t.Fatalf("err=%v want ErrWebsiteNotFound", err)
				}
				return
			}
			if err != nil || cfg.IndexDocument != "index.html" {
				t.Fatalf("cfg=%+v err=%v", cfg, err)
			}
		})
	}
}
