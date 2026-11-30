package s3

import (
	"encoding/xml"
	"errors"
	"fmt"

	"github.com/anclavehq/hangar/internal/service/bucket"
)

var (
	errRoutingRuleWithoutRedirect = errors.New("RoutingRule requires a Redirect element")
	errRedirectAllWithoutHost     = errors.New("RedirectAllRequestsTo requires a HostName element")
)

type IndexDocumentXML struct {
	Suffix string `xml:"Suffix"`
}

type ErrorDocumentXML struct {
	Key string `xml:"Key"`
}

type RedirectAllRequestsToXML struct {
	HostName string `xml:"HostName"`
	Protocol string `xml:"Protocol,omitempty"`
}

type RoutingRulesXML struct {
	Rules []RoutingRuleXML `xml:"RoutingRule"`
}

type RoutingRuleXML struct {
	Condition *RoutingConditionXML `xml:"Condition,omitempty"`
	Redirect  *RoutingRedirectXML  `xml:"Redirect"`
}

type RoutingConditionXML struct {
	KeyPrefixEquals             string `xml:"KeyPrefixEquals,omitempty"`
	HTTPErrorCodeReturnedEquals string `xml:"HttpErrorCodeReturnedEquals,omitempty"`
}

type RoutingRedirectXML struct {
	Protocol             string  `xml:"Protocol,omitempty"`
	HostName             string  `xml:"HostName,omitempty"`
	ReplaceKeyPrefixWith *string `xml:"ReplaceKeyPrefixWith,omitempty"`
	ReplaceKeyWith       string  `xml:"ReplaceKeyWith,omitempty"`
	HTTPRedirectCode     string  `xml:"HttpRedirectCode,omitempty"`
}

type WebsiteConfigurationXML struct {
	XMLName               xml.Name                  `xml:"WebsiteConfiguration"`
	Xmlns                 string                    `xml:"xmlns,attr,omitempty"`
	RedirectAllRequestsTo *RedirectAllRequestsToXML `xml:"RedirectAllRequestsTo,omitempty"`
	IndexDocument         *IndexDocumentXML         `xml:"IndexDocument,omitempty"`
	ErrorDocument         *ErrorDocumentXML         `xml:"ErrorDocument,omitempty"`
	RoutingRules          *RoutingRulesXML          `xml:"RoutingRules,omitempty"`
}

func websiteConfigFromXML(in *WebsiteConfigurationXML) (*bucket.WebsiteConfig, error) {
	cfg := &bucket.WebsiteConfig{}

	if in.RedirectAllRequestsTo != nil {
		if in.RedirectAllRequestsTo.HostName == "" {
			return nil, errRedirectAllWithoutHost
		}
		cfg.RedirectAllRequestsTo = &bucket.WebsiteRedirectAll{
			HostName: in.RedirectAllRequestsTo.HostName,
			Protocol: in.RedirectAllRequestsTo.Protocol,
		}
	}

	if in.IndexDocument != nil {
		cfg.IndexDocument = in.IndexDocument.Suffix
	}
	if in.ErrorDocument != nil {
		cfg.ErrorDocument = in.ErrorDocument.Key
	}

	if in.RoutingRules == nil {
		return cfg, nil
	}

	cfg.RoutingRules = make([]bucket.WebsiteRoutingRule, 0, len(in.RoutingRules.Rules))
	for i, rule := range in.RoutingRules.Rules {
		if rule.Redirect == nil {
			return nil, fmt.Errorf("routing rule %d: %w", i+1, errRoutingRuleWithoutRedirect)
		}
		cfg.RoutingRules = append(cfg.RoutingRules, routingRuleFromXML(&rule))
	}
	return cfg, nil
}

func routingRuleFromXML(in *RoutingRuleXML) bucket.WebsiteRoutingRule {
	rule := bucket.WebsiteRoutingRule{
		Redirect: bucket.WebsiteRedirect{
			Protocol:             in.Redirect.Protocol,
			HostName:             in.Redirect.HostName,
			ReplaceKeyPrefixWith: in.Redirect.ReplaceKeyPrefixWith,
			ReplaceKeyWith:       in.Redirect.ReplaceKeyWith,
			HTTPRedirectCode:     in.Redirect.HTTPRedirectCode,
		},
	}

	if in.Condition != nil {
		rule.Condition = &bucket.WebsiteCondition{
			KeyPrefixEquals:             in.Condition.KeyPrefixEquals,
			HTTPErrorCodeReturnedEquals: in.Condition.HTTPErrorCodeReturnedEquals,
		}
	}
	return rule
}

func websiteConfigToXML(cfg *bucket.WebsiteConfig) WebsiteConfigurationXML {
	out := WebsiteConfigurationXML{Xmlns: xmlNamespace}

	if r := cfg.RedirectAllRequestsTo; r != nil {
		out.RedirectAllRequestsTo = &RedirectAllRequestsToXML{HostName: r.HostName, Protocol: r.Protocol}
	}
	if cfg.IndexDocument != "" {
		out.IndexDocument = &IndexDocumentXML{Suffix: cfg.IndexDocument}
	}
	if cfg.ErrorDocument != "" {
		out.ErrorDocument = &ErrorDocumentXML{Key: cfg.ErrorDocument}
	}

	if len(cfg.RoutingRules) == 0 {
		return out
	}

	out.RoutingRules = &RoutingRulesXML{Rules: make([]RoutingRuleXML, 0, len(cfg.RoutingRules))}
	for _, rule := range cfg.RoutingRules {
		out.RoutingRules.Rules = append(out.RoutingRules.Rules, routingRuleToXML(rule))
	}
	return out
}

func routingRuleToXML(rule bucket.WebsiteRoutingRule) RoutingRuleXML {
	out := RoutingRuleXML{
		Redirect: &RoutingRedirectXML{
			Protocol:             rule.Redirect.Protocol,
			HostName:             rule.Redirect.HostName,
			ReplaceKeyPrefixWith: rule.Redirect.ReplaceKeyPrefixWith,
			ReplaceKeyWith:       rule.Redirect.ReplaceKeyWith,
			HTTPRedirectCode:     rule.Redirect.HTTPRedirectCode,
		},
	}

	if c := rule.Condition; c != nil {
		out.Condition = &RoutingConditionXML{
			KeyPrefixEquals:             c.KeyPrefixEquals,
			HTTPErrorCodeReturnedEquals: c.HTTPErrorCodeReturnedEquals,
		}
	}
	return out
}
