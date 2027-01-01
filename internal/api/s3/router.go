package s3

import (
	"errors"
	"fmt"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/api/clientip"
	"github.com/anclavehq/hangar/internal/api/objectkey"
	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/iam"
	"github.com/anclavehq/hangar/internal/service/metrics"
	"github.com/anclavehq/hangar/internal/storage"
	"github.com/anclavehq/hangar/pkg/ioutils"
	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
)

const readBufferBytes = 16 << 10

func adaptRequest(c *fiber.Ctx) *Request {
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
		source:   fasthttpHeaderSource{req: c.Request()},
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

func sigv4Middleware(now func() time.Time, sessions bool) fiber.Handler {
	return func(c *fiber.Ctx) error {
		if c.Method() == fiber.MethodOptions {
			return c.Next()
		}

		if isPostPolicyUpload(c) {
			c.Locals(clockLocal, now)
			return c.Next()
		}

		if c.Get(fiber.HeaderAuthorization) == "" && c.Query("X-Amz-Signature") == "" {
			c.Locals("s3_anonymous", true)
			return c.Next()
		}

		req := adaptRequest(c)

		var k *auth.S3Key
		var session *iam.ActiveSession
		lookup := func(accessKeyID string) (string, error) {
			key, secret, active, err := loadCredentials(accessKeyID, sessions)
			if err != nil {
				return "", err
			}
			k, session = key, active
			return secret, nil
		}

		current := now()
		ah, err := Verify(req, lookup, current)
		if err != nil {
			return s3AuthError(c, err)
		}

		if session != nil {
			sessionKey, err := sessionCredentials(session, presentedSecurityToken(c), current)
			if err != nil {
				return sessionCredentialsError(c, err)
			}
			c.Locals("s3_key", sessionKey)
			c.Locals("s3_auth", ah)
			return c.Next()
		}

		if k == nil || k.AccessKeyID != ah.AccessKeyID {
			return writeError(c, fiber.StatusForbidden, "InvalidAccessKeyId", "unknown access key", c.Path())
		}
		if presentedSecurityToken(c) != "" {
			return writeError(c, fiber.StatusBadRequest, "InvalidToken", "only session credentials take a security token", c.Path())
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
	return listenWithTimeouts(app, addr, ioutils.DefaultConnTimeouts)
}

func listenWithTimeouts(app *fiber.App, addr string, timeouts ioutils.ConnTimeouts) error {
	cfg := ioutils.ListenConfig{Network: app.Config().Network, Addr: addr, Timeouts: timeouts}
	if config.TLSEnabled() {
		cfg.TLSCertFile = config.TLSCertFile()
		cfg.TLSKeyFile = config.TLSKeyFile()
	}

	ln, err := ioutils.Listen(cfg)
	if err != nil {
		return fmt.Errorf("start S3 listener: %w", err)
	}

	if base := config.S3VirtualHostBase(); base != "" {
		app.Server().Handler = virtualHostWrap(base, app.Handler())
		log.Info().Msgf("S3 virtual-host addressing enabled (base=%s)", base)
	}

	return app.Listener(ln)
}

func releaseHeaderDeadlineMiddleware(c *fiber.Ctx) error {
	ioutils.ReleaseHeaderDeadline(c.Context().Conn())
	return c.Next()
}

func recoverMiddleware(c *fiber.Ctx) (err error) {
	defer func() {
		r := recover()
		if r == nil {
			return
		}

		reqID, _ := c.Locals("s3_req_id").(string)
		log.Error().Str("req_id", reqID).Str("method", c.Method()).Str("path", c.Path()).Str("panic", fmt.Sprint(r)).Str("stack", string(debug.Stack())).Msg("s3 handler panic")

		c.Response().ResetBody()
		err = writeError(c, fiber.StatusInternalServerError, "InternalError", "handler panic", c.Path())
	}()

	return c.Next()
}

func activityMiddleware(c *fiber.Ctx) error {
	defer storage.BeginActivity()()
	return c.Next()
}

func NewRouter(now func() time.Time) *fiber.App {
	fiberConfig := fiber.Config{
		BodyLimit:                    0,
		StreamRequestBody:            true,
		StrictRouting:                true,
		Immutable:                    true,
		DisablePreParseMultipartForm: true,
		IdleTimeout:                  3 * time.Minute,
		ReadBufferSize:               readBufferBytes,
		DisableStartupMessage:        true,
		Network:                      "tcp",
	}
	clientip.Configure(&fiberConfig)
	app := fiber.New(fiberConfig)

	app.Use(recoverMiddleware)
	app.Use(clientip.Middleware())
	app.Use(releaseHeaderDeadlineMiddleware)

	if config.MetricsEnabled() {
		app.Use(metrics.Middleware("s3"))
	}

	app.Use(activityMiddleware)
	app.Use(securityHeadersMiddleware)
	app.Use(accessLogMiddleware)
	app.Use(objectKeyMiddleware)
	app.Use(corsResponseMiddleware)

	stsEnabled := config.STSEnabled()
	registerSTS(app, now, stsEnabled)

	app.Use(sigv4Middleware(now, stsEnabled))
	app.Use(subresourceGuardMiddleware)
	app.Use(policyMiddleware)
	app.Use(identityMiddleware)
	app.Use(auditMiddleware)

	app.Get("/", handleListBuckets)

	for _, path := range []string{"/:bucket", "/:bucket/"} {
		app.Options(path, handleCORSPreflight)
		app.Put(path, handleCreateBucket)
		app.Delete(path, handleDeleteBucket)
		app.Head(path, handleHeadBucket)
		app.Post(path, handleBucketPost)
		app.Get(path, handleListObjectsV2)
	}

	app.Options("/:bucket/*", handleCORSPreflight)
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
