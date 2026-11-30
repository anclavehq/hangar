package bucket

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/cockroachdb/pebble"

	"github.com/anclavehq/hangar/internal/database"
)

var (
	ErrWebsiteNotFound = errors.New("website configuration not found")
	ErrInvalidWebsite  = errors.New("invalid website configuration")
)

const (
	maxWebsiteRoutingRules     = 50
	defaultWebsiteRedirectCode = 301
)

type WebsiteConfig struct {
	IndexDocument         string               `json:"index_document,omitempty"`
	ErrorDocument         string               `json:"error_document,omitempty"`
	RedirectAllRequestsTo *WebsiteRedirectAll  `json:"redirect_all_requests_to,omitempty"`
	RoutingRules          []WebsiteRoutingRule `json:"routing_rules,omitempty"`
}

type WebsiteRedirectAll struct {
	HostName string `json:"host_name"`
	Protocol string `json:"protocol,omitempty"`
}

type WebsiteRoutingRule struct {
	Condition *WebsiteCondition `json:"condition,omitempty"`
	Redirect  WebsiteRedirect   `json:"redirect"`
}

type WebsiteCondition struct {
	KeyPrefixEquals             string `json:"key_prefix_equals,omitempty"`
	HTTPErrorCodeReturnedEquals string `json:"http_error_code_returned_equals,omitempty"`
}

type WebsiteRedirect struct {
	Protocol             string  `json:"protocol,omitempty"`
	HostName             string  `json:"host_name,omitempty"`
	ReplaceKeyPrefixWith *string `json:"replace_key_prefix_with,omitempty"`
	ReplaceKeyWith       string  `json:"replace_key_with,omitempty"`
	HTTPRedirectCode     string  `json:"http_redirect_code,omitempty"`
}

func websiteKey(bucket string) []byte {
	return []byte(fmt.Sprintf("website:%s", bucket))
}

var cachedWebsites = database.NewRecordCache[WebsiteConfig]()

func PutWebsite(bucket string, cfg *WebsiteConfig) error {
	unlock := lockBucket(bucket)
	defer unlock()

	if _, err := GetBucket(bucket); err != nil {
		return err
	}
	if err := ValidateWebsite(cfg); err != nil {
		return err
	}

	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal website: %w", err)
	}
	if err := db.Put(websiteKey(bucket), data); err != nil {
		return fmt.Errorf("store website for bucket %s: %w", bucket, err)
	}
	return nil
}

func GetWebsite(bucket string) (*WebsiteConfig, error) {
	db := database.LocalStore()
	if db == nil {
		return nil, fmt.Errorf("database not initialized")
	}

	cfg, err := cachedWebsites.Get(db, websiteKey(bucket), decodeWebsite)
	if err != nil {
		if errors.Is(err, pebble.ErrNotFound) {
			return nil, ErrWebsiteNotFound
		}
		return nil, fmt.Errorf("get website for bucket %s: %w", bucket, err)
	}
	return &cfg, nil
}

func decodeWebsite(data []byte) (WebsiteConfig, error) {
	var cfg WebsiteConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("unmarshal website: %w", err)
	}
	return cfg, nil
}

func DeleteWebsite(bucket string) error {
	db := database.LocalStore()
	if db == nil {
		return fmt.Errorf("database not initialized")
	}
	if err := db.Delete(websiteKey(bucket)); err != nil {
		return fmt.Errorf("delete website for bucket %s: %w", bucket, err)
	}
	return nil
}

func ValidateWebsite(cfg *WebsiteConfig) error {
	if cfg.RedirectAllRequestsTo != nil {
		return validateRedirectAll(cfg)
	}

	if cfg.IndexDocument == "" {
		return fmt.Errorf("%w: a value for IndexDocument Suffix must be provided if RedirectAllRequestsTo is empty", ErrInvalidWebsite)
	}
	if strings.Contains(cfg.IndexDocument, "/") {
		return fmt.Errorf("%w: the IndexDocument Suffix is not well formed", ErrInvalidWebsite)
	}
	if len(cfg.RoutingRules) > maxWebsiteRoutingRules {
		return fmt.Errorf("%w: at most %d routing rules are allowed", ErrInvalidWebsite, maxWebsiteRoutingRules)
	}

	for i := range cfg.RoutingRules {
		if err := validateRoutingRule(&cfg.RoutingRules[i]); err != nil {
			return fmt.Errorf("routing rule %d: %w", i+1, err)
		}
	}
	return nil
}

func validateRedirectAll(cfg *WebsiteConfig) error {
	if cfg.IndexDocument != "" || cfg.ErrorDocument != "" || len(cfg.RoutingRules) > 0 {
		return fmt.Errorf("%w: RedirectAllRequestsTo cannot be provided in conjunction with other Routing/Redirect configurations", ErrInvalidWebsite)
	}
	if cfg.RedirectAllRequestsTo.HostName == "" {
		return fmt.Errorf("%w: RedirectAllRequestsTo requires a HostName", ErrInvalidWebsite)
	}
	return validateProtocol(cfg.RedirectAllRequestsTo.Protocol)
}

func validateRoutingRule(rule *WebsiteRoutingRule) error {
	if c := rule.Condition; c != nil {
		if c.KeyPrefixEquals == "" && c.HTTPErrorCodeReturnedEquals == "" {
			return fmt.Errorf("%w: Condition requires KeyPrefixEquals or HttpErrorCodeReturnedEquals", ErrInvalidWebsite)
		}
		if c.HTTPErrorCodeReturnedEquals != "" && !isHTTPCodeIn(c.HTTPErrorCodeReturnedEquals, 400, 599) {
			return fmt.Errorf("%w: the provided HTTP error code (%s) is not valid, valid codes are 4XX or 5XX", ErrInvalidWebsite, c.HTTPErrorCodeReturnedEquals)
		}
	}

	r := &rule.Redirect
	if r.Protocol == "" && r.HostName == "" && r.ReplaceKeyPrefixWith == nil && r.ReplaceKeyWith == "" && r.HTTPRedirectCode == "" {
		return fmt.Errorf("%w: Redirect requires at least one of Protocol, HostName, ReplaceKeyPrefixWith, ReplaceKeyWith or HttpRedirectCode", ErrInvalidWebsite)
	}
	if r.ReplaceKeyPrefixWith != nil && r.ReplaceKeyWith != "" {
		return fmt.Errorf("%w: you can only define ReplaceKeyPrefixWith or ReplaceKeyWith but not both", ErrInvalidWebsite)
	}
	if r.HTTPRedirectCode != "" && !isHTTPCodeIn(r.HTTPRedirectCode, 301, 399) {
		return fmt.Errorf("%w: the provided HTTP redirect code (%s) is not valid, valid codes are 3XX except 300", ErrInvalidWebsite, r.HTTPRedirectCode)
	}
	return validateProtocol(r.Protocol)
}

func validateProtocol(protocol string) error {
	switch protocol {
	case "", "http", "https":
		return nil
	}
	return fmt.Errorf("%w: invalid protocol %q, valid values are http or https", ErrInvalidWebsite, protocol)
}

func isHTTPCodeIn(code string, low, high int) bool {
	n, err := strconv.Atoi(code)
	return err == nil && n >= low && n <= high
}

func (cfg *WebsiteConfig) RuleForKey(key string) *WebsiteRoutingRule {
	for i := range cfg.RoutingRules {
		rule := &cfg.RoutingRules[i]
		if rule.Condition == nil {
			return rule
		}
		if rule.Condition.HTTPErrorCodeReturnedEquals == "" && strings.HasPrefix(key, rule.Condition.KeyPrefixEquals) {
			return rule
		}
	}
	return nil
}

func (cfg *WebsiteConfig) RuleForError(key string, status int) *WebsiteRoutingRule {
	code := strconv.Itoa(status)
	for i := range cfg.RoutingRules {
		rule := &cfg.RoutingRules[i]
		if rule.Condition == nil || rule.Condition.HTTPErrorCodeReturnedEquals != code {
			continue
		}
		if strings.HasPrefix(key, rule.Condition.KeyPrefixEquals) {
			return rule
		}
	}
	return nil
}

func (rule *WebsiteRoutingRule) TargetKey(key string) string {
	r := &rule.Redirect
	switch {
	case r.ReplaceKeyWith != "":
		return r.ReplaceKeyWith
	case r.ReplaceKeyPrefixWith == nil:
		return key
	case rule.Condition == nil:
		return *r.ReplaceKeyPrefixWith + key
	default:
		return *r.ReplaceKeyPrefixWith + strings.TrimPrefix(key, rule.Condition.KeyPrefixEquals)
	}
}

func (rule *WebsiteRoutingRule) StatusCode() int {
	if n, err := strconv.Atoi(rule.Redirect.HTTPRedirectCode); err == nil {
		return n
	}
	return defaultWebsiteRedirectCode
}
