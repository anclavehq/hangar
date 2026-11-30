package s3

import (
	"errors"
	"net/url"
	"strings"

	"github.com/gofiber/fiber/v2"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
	"github.com/anclavehq/hangar/internal/storage"
)

type websiteDocument struct {
	key        string
	meta       *storage.Metadatas
	isNotFound bool
}

func isAnonymous(c *fiber.Ctx) bool {
	v, _ := c.Locals("s3_anonymous").(bool)
	return v
}

func websiteConfigForRequest(c *fiber.Ctx, info *bucket.BucketInfo) (*bucket.WebsiteConfig, error) {
	if !isAnonymous(c) || !(info.PubliclyReadable() || policyAllows(c)) {
		return nil, nil
	}

	cfg, err := bucket.GetWebsite(info.Name)
	if errors.Is(err, bucket.ErrWebsiteNotFound) {
		return nil, nil
	}
	return cfg, err
}

func serveWebsiteGet(c *fiber.Ctx, info *bucket.BucketInfo, key string, cfg *bucket.WebsiteConfig) error {
	doc, resp := resolveWebsiteDocument(c, info.Name, key, cfg)
	if resp != nil {
		return resp()
	}

	if !doc.isNotFound {
		return sendObject(c, info, doc.key, doc.meta)
	}

	setObjectHeaders(c, doc.meta)
	setCacheControl(c, info.PubliclyReadable(), doc.meta.CacheControl)
	c.Status(fiber.StatusNotFound)
	return serveFullObject(c, info.Name, doc.key, doc.meta, nil)
}

func serveWebsiteHead(c *fiber.Ctx, info *bucket.BucketInfo, key string, cfg *bucket.WebsiteConfig) error {
	doc, resp := resolveWebsiteDocument(c, info.Name, key, cfg)
	if resp != nil {
		return resp()
	}

	if !doc.isNotFound {
		return sendObjectHead(c, info, doc.meta)
	}

	setObjectHeaders(c, doc.meta)
	setCacheControl(c, info.PubliclyReadable(), doc.meta.CacheControl)
	c.Status(fiber.StatusNotFound)
	c.Response().Header.SetContentLength(int(doc.meta.Size))
	return nil
}

func resolveWebsiteDocument(c *fiber.Ctx, name, key string, cfg *bucket.WebsiteConfig) (*websiteDocument, errorResponse) {
	if r := cfg.RedirectAllRequestsTo; r != nil {
		return nil, websiteRedirect(c, requestProtocol(c, r.Protocol)+"://"+r.HostName+escapeWebsitePath("/"+key), fiber.StatusMovedPermanently)
	}

	if rule := cfg.RuleForKey(key); rule != nil {
		return nil, routingRuleRedirect(c, name, key, rule)
	}

	target := key
	isFolder := key == "" || strings.HasSuffix(key, "/")
	if isFolder {
		target = key + cfg.IndexDocument
	}

	m, err := currentWebsiteObject(name, target)
	if err != nil {
		return nil, internalWebsiteError(c, name, target, err)
	}
	if m != nil {
		return websiteObjectDocument(c, name, target, m)
	}

	if !isFolder {
		index, err := currentWebsiteObject(name, key+"/"+cfg.IndexDocument)
		if err != nil {
			return nil, internalWebsiteError(c, name, key, err)
		}
		if index != nil {
			return nil, websiteRedirect(c, escapeWebsitePath(websitePathPrefix(c, name)+"/"+key+"/"), fiber.StatusFound)
		}
	}

	return websiteNotFound(c, name, key, cfg)
}

func websiteObjectDocument(c *fiber.Ctx, name, key string, m *storage.Metadatas) (*websiteDocument, errorResponse) {
	location := m.WebsiteRedirectLocation
	if location == "" {
		return &websiteDocument{key: key, meta: m}, nil
	}

	if strings.HasPrefix(location, "/") {
		location = websitePathPrefix(c, name) + location
	}
	return nil, websiteRedirect(c, location, fiber.StatusMovedPermanently)
}

func websiteNotFound(c *fiber.Ctx, name, key string, cfg *bucket.WebsiteConfig) (*websiteDocument, errorResponse) {
	if rule := cfg.RuleForError(key, fiber.StatusNotFound); rule != nil {
		return nil, routingRuleRedirect(c, name, key, rule)
	}

	noSuchKey := func() error {
		return writeError(c, fiber.StatusNotFound, "NoSuchKey", "The specified key does not exist.", "/"+name+"/"+key)
	}
	if cfg.ErrorDocument == "" {
		return nil, noSuchKey
	}

	m, err := currentWebsiteObject(name, cfg.ErrorDocument)
	if err != nil {
		return nil, internalWebsiteError(c, name, cfg.ErrorDocument, err)
	}
	if m == nil {
		return nil, noSuchKey
	}
	return &websiteDocument{key: cfg.ErrorDocument, meta: m, isNotFound: true}, nil
}

func currentWebsiteObject(name, key string) (*storage.Metadatas, error) {
	m, err := object.GetMetadata(name, key)
	if errors.Is(err, storage.ErrMetadataNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if m.IsDeleteMarker {
		return nil, nil
	}
	return m, nil
}

func routingRuleRedirect(c *fiber.Ctx, name, key string, rule *bucket.WebsiteRoutingRule) errorResponse {
	host := rule.Redirect.HostName
	pathPrefix := ""
	if host == "" {
		host = string(c.Request().Host())
		pathPrefix = websitePathPrefix(c, name)
	}

	location := requestProtocol(c, rule.Redirect.Protocol) + "://" + host + escapeWebsitePath(pathPrefix+"/"+rule.TargetKey(key))
	return websiteRedirect(c, location, rule.StatusCode())
}

func websiteRedirect(c *fiber.Ctx, location string, status int) errorResponse {
	return func() error {
		c.Set(fiber.HeaderLocation, location)
		c.Status(status)
		return nil
	}
}

func internalWebsiteError(c *fiber.Ctx, name, key string, err error) errorResponse {
	return func() error {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name+"/"+key)
	}
}

func requestProtocol(c *fiber.Ctx, configured string) string {
	if configured != "" {
		return configured
	}
	return c.Protocol()
}

func websitePathPrefix(c *fiber.Ctx, name string) string {
	if c.Context().UserValue(vhOrigPathKey) != nil {
		return ""
	}
	return "/" + name
}

func escapeWebsitePath(path string) string {
	return (&url.URL{Path: path}).EscapedPath()
}
