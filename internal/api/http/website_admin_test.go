package http

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

func TestAdminWebsiteSetKeepsRoutingRules(t *testing.T) {
	s := newTestServer(t)
	s.createBucket(t, "siterules")

	rules := []bucket.WebsiteRoutingRule{{
		Condition: &bucket.WebsiteCondition{KeyPrefixEquals: "old/"},
		Redirect:  bucket.WebsiteRedirect{ReplaceKeyWith: "new.html"},
	}}
	if err := bucket.PutWebsite("siterules", &bucket.WebsiteConfig{IndexDocument: "index.html", RoutingRules: rules}); err != nil {
		t.Fatalf("seed website: %v", err)
	}

	resp := s.do(t, http.MethodPut, "/admin/buckets/siterules/website", bytes.NewReader([]byte(`{"index_document":"home.html","error_document":"404.html"}`)), "application/json")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin set status=%d", resp.StatusCode)
	}

	cfg, err := bucket.GetWebsite("siterules")
	if err != nil {
		t.Fatalf("GetWebsite: %v", err)
	}
	if cfg.IndexDocument != "home.html" || cfg.ErrorDocument != "404.html" {
		t.Fatalf("documents not updated: %+v", cfg)
	}
	if len(cfg.RoutingRules) != 1 || cfg.RoutingRules[0].Redirect.ReplaceKeyWith != "new.html" {
		t.Fatalf("routing rules lost: %+v", cfg.RoutingRules)
	}
}
