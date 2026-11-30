package s3

import (
	"encoding/xml"
	"errors"
	"strconv"
	"strings"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/gofiber/fiber/v2"
)

type CORSRuleXML struct {
	ID             string   `xml:"ID,omitempty"`
	AllowedOrigins []string `xml:"AllowedOrigin"`
	AllowedMethods []string `xml:"AllowedMethod"`
	AllowedHeaders []string `xml:"AllowedHeader,omitempty"`
	ExposeHeaders  []string `xml:"ExposeHeader,omitempty"`
	MaxAgeSeconds  int      `xml:"MaxAgeSeconds,omitempty"`
}

type CORSConfigurationXML struct {
	XMLName xml.Name      `xml:"CORSConfiguration"`
	Xmlns   string        `xml:"xmlns,attr,omitempty"`
	Rules   []CORSRuleXML `xml:"CORSRule"`
}

func toCORSXML(cfg *bucket.CORSConfiguration) CORSConfigurationXML {
	out := CORSConfigurationXML{Xmlns: xmlNamespace}
	for _, r := range cfg.Rules {
		out.Rules = append(out.Rules, CORSRuleXML{
			ID:             r.ID,
			AllowedOrigins: r.AllowedOrigins,
			AllowedMethods: r.AllowedMethods,
			AllowedHeaders: r.AllowedHeaders,
			ExposeHeaders:  r.ExposeHeaders,
			MaxAgeSeconds:  r.MaxAgeSeconds,
		})
	}
	return out
}

func fromCORSXML(in *CORSConfigurationXML) *bucket.CORSConfiguration {
	cfg := &bucket.CORSConfiguration{}
	for _, r := range in.Rules {
		cfg.Rules = append(cfg.Rules, bucket.CORSRule{
			ID:             r.ID,
			AllowedOrigins: r.AllowedOrigins,
			AllowedMethods: r.AllowedMethods,
			AllowedHeaders: r.AllowedHeaders,
			ExposeHeaders:  r.ExposeHeaders,
			MaxAgeSeconds:  r.MaxAgeSeconds,
		})
	}
	return cfg
}

func handleGetBucketCORS(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	cfg, err := bucket.GetCORS(name)
	if err != nil {
		if errors.Is(err, bucket.ErrCORSNotFound) {
			return writeError(c, fiber.StatusNotFound, "NoSuchCORSConfiguration", "The CORS configuration does not exist", "/"+name)
		}
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return writeXML(c, fiber.StatusOK, toCORSXML(cfg))
}

func handlePutBucketCORS(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	body, err := readControlBody(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}
	if len(body) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "empty cors body", "/"+name)
	}

	var in CORSConfigurationXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", err.Error(), "/"+name)
	}
	if len(in.Rules) == 0 {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "at least one CORSRule required", "/"+name)
	}

	for _, r := range in.Rules {
		if len(r.AllowedOrigins) == 0 || len(r.AllowedMethods) == 0 {
			return writeError(c, fiber.StatusBadRequest, "MalformedXML", "AllowedOrigin and AllowedMethod are required", "/"+name)
		}
	}

	if err := bucket.PutCORS(name, fromCORSXML(&in)); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return sendEmptyOK(c)
}

func handleDeleteBucketCORS(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	if err := bucket.DeleteCORS(name); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	return c.SendStatus(fiber.StatusNoContent)
}

const (
	corsVary                  = "Origin, Access-Control-Request-Headers, Access-Control-Request-Method"
	corsMissingOriginMessage  = "Insufficient information. Origin request header needed."
	corsInvalidMethodMessage  = "Invalid Access-Control-Request-Method: "
	corsBucketNotFoundMessage = "CORSResponse: Bucket not found"
	corsNotEnabledMessage     = "CORSResponse: CORS is not enabled for this bucket."
	corsNotAllowedMessage     = "CORSResponse: This CORS request is not allowed. This is usually because the evalution of Origin, request method / Access-Control-Request-Method or Access-Control-Request-Headers are not whitelisted by the resource's CORS spec."
)

func handleCORSPreflight(c *fiber.Ctx) error {
	name := c.Params("bucket")
	resource := c.Path()

	origin := c.Get("Origin")
	if origin == "" {
		return writeError(c, fiber.StatusBadRequest, "BadRequest", corsMissingOriginMessage, resource)
	}

	method := c.Get("Access-Control-Request-Method")
	if !isCORSMethod(method) {
		if method == "" {
			method = "null"
		}
		return writeError(c, fiber.StatusBadRequest, "BadRequest", corsInvalidMethodMessage+method, resource)
	}

	cfg, err := bucket.GetCORS(name)
	if err != nil {
		return corsConfigError(c, name, resource, err)
	}

	headers := splitCSV(c.Get("Access-Control-Request-Headers"))

	rule, ok := bucket.MatchCORS(cfg, origin, method, headers)
	if !ok {
		return writeError(c, fiber.StatusForbidden, "AccessForbidden", corsNotAllowedMessage, resource)
	}

	applyCORSResponse(c, rule, origin, headers)
	return sendEmptyOK(c)
}

func corsConfigError(c *fiber.Ctx, name, resource string, err error) error {
	if !errors.Is(err, bucket.ErrCORSNotFound) {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), resource)
	}

	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusForbidden, "AccessForbidden", corsBucketNotFoundMessage, resource)
	}

	return writeError(c, fiber.StatusForbidden, "AccessForbidden", corsNotEnabledMessage, resource)
}

func isCORSMethod(method string) bool {
	switch strings.ToUpper(method) {
	case fiber.MethodGet, fiber.MethodPut, fiber.MethodPost, fiber.MethodDelete, fiber.MethodHead:
		return true
	}
	return false
}

func corsResponseMiddleware(c *fiber.Ctx) error {
	if err := c.Next(); err != nil {
		return err
	}

	origin := c.Get("Origin")
	name := requestBucketName(c)
	if origin == "" || name == "" {
		return nil
	}

	cfg, err := bucket.GetCORS(name)
	if err != nil {
		return nil
	}

	rule, ok := bucket.MatchCORS(cfg, origin, c.Method(), nil)
	if !ok {
		return nil
	}

	applyCORSResponse(c, rule, origin, nil)
	return nil
}

func requestBucketName(c *fiber.Ctx) string {
	if name := c.Params("bucket"); name != "" {
		return name
	}

	name, _, _ := strings.Cut(strings.TrimPrefix(c.Path(), "/"), "/")
	return name
}

func applyCORSResponse(c *fiber.Ctx, rule *bucket.CORSRule, origin string, requested []string) {
	if rule.MatchesAnyOrigin(origin) {
		c.Set("Access-Control-Allow-Origin", "*")
	} else {
		c.Set("Access-Control-Allow-Origin", origin)
		c.Set("Access-Control-Allow-Credentials", "true")
	}
	c.Set("Vary", corsVary)

	if len(rule.AllowedMethods) > 0 {
		c.Set("Access-Control-Allow-Methods", strings.Join(rule.AllowedMethods, ", "))
	}

	if len(requested) > 0 {
		c.Set("Access-Control-Allow-Headers", strings.Join(requested, ", "))
	}

	if len(rule.ExposeHeaders) > 0 {
		c.Set("Access-Control-Expose-Headers", strings.Join(rule.ExposeHeaders, ", "))
	}

	if rule.MaxAgeSeconds > 0 {
		c.Set("Access-Control-Max-Age", strconv.Itoa(rule.MaxAgeSeconds))
	}
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
