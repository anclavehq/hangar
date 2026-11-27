package s3

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
	"github.com/sowahq/hangar/internal/api/objectkey"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/metrics"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/valyala/fasthttp"
)

func adaptRequest(c *fiber.Ctx) *Request {
	h := make(http.Header)
	for k, v := range c.Request().Header.All() {
		h.Add(string(k), string(v))
	}

	if h.Get("Host") == "" {
		h.Set("Host", string(c.Request().Host()))
	}

	rawPath := string(c.Request().URI().PathOriginal())
	if v := c.Context().UserValue(vhOrigPathKey); v != nil {
		if s, ok := v.(string); ok {
			rawPath = s
		}
	}

	path, err := url.PathUnescape(rawPath)
	if err != nil {
		path = rawPath
	}

	return &Request{
		Method:   string(c.Method()),
		Path:     path,
		RawQuery: string(c.Request().URI().QueryString()),
		Headers:  h,
	}
}

const objectKeyLocal = "s3_object_key"

func objectKeyMiddleware(c *fiber.Ctx) error {
	key, err := objectkey.FromPath(c.Path())
	if err != nil {
		return writeError(c, fiber.StatusBadRequest, "InvalidURI", "Couldn't parse the specified URI.", c.Path())
	}

	c.Locals(objectKeyLocal, key)
	return c.Next()
}

func objectKey(c *fiber.Ctx) string {
	key, _ := c.Locals(objectKeyLocal).(string)
	return key
}

func sigv4Middleware(now func() time.Time) fiber.Handler {
	return func(c *fiber.Ctx) error {
		if c.Method() == fiber.MethodOptions {
			return c.Next()
		}

		if isPostPolicyUpload(c) {
			return c.Next()
		}

		if c.Get(fiber.HeaderAuthorization) == "" && c.Query("X-Amz-Signature") == "" {
			if c.Method() == fiber.MethodGet || c.Method() == fiber.MethodHead {
				c.Locals("s3_anonymous", true)
				return c.Next()
			}
			return writeError(c, fiber.StatusForbidden, "AccessDenied", "anonymous access denied", c.Path())
		}

		req := adaptRequest(c)

		var k *auth.S3Key
		lookup := func(accessKeyID string) (string, error) {
			key, err := auth.GetS3Key(accessKeyID)
			if err != nil {
				return "", err
			}
			k = key
			return key.SecretKey, nil
		}

		ah, err := Verify(req, lookup, now())
		if err != nil {
			return s3AuthError(c, err)
		}

		if k == nil || k.AccessKeyID != ah.AccessKeyID {
			return writeError(c, fiber.StatusForbidden, "InvalidAccessKeyId", "unknown access key", c.Path())
		}

		c.Locals("s3_key", k)
		c.Locals("s3_auth", ah)
		return c.Next()
	}
}

func isPostPolicyUpload(c *fiber.Ctx) bool {
	if c.Method() != fiber.MethodPost {
		return false
	}

	if !strings.HasPrefix(string(c.Request().Header.ContentType()), "multipart/form-data") {
		return false
	}

	if c.Get(fiber.HeaderAuthorization) != "" || len(c.Request().URI().QueryString()) > 0 {
		return false
	}

	bucketName := strings.TrimSuffix(strings.TrimPrefix(c.Path(), "/"), "/")
	return bucketName != "" && !strings.Contains(bucketName, "/")
}

func s3AuthError(c *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, ErrSigV4UnknownKey):
		return writeError(c, fiber.StatusForbidden, "InvalidAccessKeyId", err.Error(), c.Path())
	case errors.Is(err, ErrSigV4BadSignature):
		return writeError(c, fiber.StatusForbidden, "SignatureDoesNotMatch", err.Error(), c.Path())
	case errors.Is(err, ErrSigV4ClockSkew):
		return writeError(c, fiber.StatusForbidden, "RequestTimeTooSkewed", err.Error(), c.Path())
	case errors.Is(err, ErrSigV4Expired):
		return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), c.Path())
	case errors.Is(err, ErrSigV4UnsignedHeaders):
		return writeError(c, fiber.StatusForbidden, "AccessDenied", err.Error(), c.Path())
	case errors.Is(err, ErrSigV4ExpiresOutOfRange):
		return writeError(c, fiber.StatusBadRequest, "AuthorizationQueryParametersError", err.Error(), c.Path())
	case errors.Is(err, ErrSigV4MissingPayloadHash), errors.Is(err, ErrSigV4MissingDate):
		return writeError(c, fiber.StatusBadRequest, "InvalidRequest", err.Error(), c.Path())
	default:
		return writeError(c, fiber.StatusBadRequest, "AuthorizationHeaderMalformed", err.Error(), c.Path())
	}
}

func securityHeadersMiddleware(c *fiber.Ctx) error {
	c.Set("X-Content-Type-Options", "nosniff")
	if config.TLSEnabled() {
		c.Set("Strict-Transport-Security", "max-age=31536000")
	}
	return c.Next()
}

func Router() *fiber.App {
	return NewRouter(time.Now)
}

func Listen(app *fiber.App, addr string) error {
	tlsEnabled := config.TLSEnabled()

	base := config.S3VirtualHostBase()
	if base == "" {
		if tlsEnabled {
			return app.ListenTLS(addr, config.TLSCertFile(), config.TLSKeyFile())
		}
		return app.Listen(addr)
	}

	handler := virtualHostWrap(base, app.Handler())
	server := &fasthttp.Server{
		Handler:                      handler,
		MaxRequestBodySize:           1 << 30,
		StreamRequestBody:            true,
		DisablePreParseMultipartForm: true,
		IdleTimeout:                  3 * time.Minute,
		NoDefaultServerHeader:        true,
	}
	log.Info().Msgf("S3 virtual-host addressing enabled (base=%s)", base)

	if tlsEnabled {
		return server.ListenAndServeTLS(addr, config.TLSCertFile(), config.TLSKeyFile())
	}

	return server.ListenAndServe(addr)
}

func activityMiddleware(c *fiber.Ctx) error {
	defer storage.BeginActivity()()
	return c.Next()
}

func NewRouter(now func() time.Time) *fiber.App {
	app := fiber.New(fiber.Config{
		BodyLimit:                    0,
		StreamRequestBody:            true,
		DisablePreParseMultipartForm: true,
		IdleTimeout:                  3 * time.Minute,
		DisableStartupMessage:        true,
		Network:                      "tcp",
	})

	if config.MetricsEnabled() {
		app.Use(metrics.Middleware("s3"))
	}

	app.Use(activityMiddleware)
	app.Use(securityHeadersMiddleware)
	app.Use(accessLogMiddleware)
	app.Use(objectKeyMiddleware)
	app.Use(corsResponseMiddleware)
	app.Use(sigv4Middleware(now))

	app.Options("/:bucket", handleCORSPreflight)
	app.Options("/:bucket/*", handleCORSPreflight)

	app.Get("/", handleListBuckets)
	app.Put("/:bucket", handleCreateBucket)
	app.Delete("/:bucket", handleDeleteBucket)
	app.Head("/:bucket", handleHeadBucket)
	app.Post("/:bucket", handleBucketPost)
	app.Get("/:bucket", handleListObjectsV2)

	app.Head("/:bucket/*", handleHeadObject)
	app.Get("/:bucket/*", handleObjectGet)
	app.Put("/:bucket/*", handleObjectPut)
	app.Post("/:bucket/*", handleObjectPost)
	app.Delete("/:bucket/*", handleObjectDelete)

	app.Hooks().OnListen(func(data fiber.ListenData) error {
		log.Info().Msgf("Started S3 server on %s:%s", data.Host, data.Port)
		return nil
	})

	return app
}
