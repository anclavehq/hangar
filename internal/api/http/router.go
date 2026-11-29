package http

import (
	"fmt"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/limiter"
	"github.com/phuslu/log"
	"github.com/sowahq/hangar/internal/api/http/admin"
	"github.com/sowahq/hangar/internal/api/http/handlers"
	"github.com/sowahq/hangar/internal/api/http/middleware"
	"github.com/sowahq/hangar/internal/api/http/response"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/metrics"
	"github.com/sowahq/hangar/pkg/ioutils"
)

const readBufferBytes = 16 << 10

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
		return fmt.Errorf("start HTTP listener: %w", err)
	}

	return app.Listener(ln)
}

func Router() *fiber.App {
	router := fiber.New(fiber.Config{
		BodyLimit:                    0,
		StreamRequestBody:            true,
		DisablePreParseMultipartForm: true,
		IdleTimeout:                  3 * time.Minute,
		ReadBufferSize:               readBufferBytes,
		DisableStartupMessage:        true,
		Network:                      "tcp",
		ErrorHandler:                 response.ErrorHandler,
	})

	router.Use(middleware.Recover())
	router.Use(middleware.ReleaseHeaderDeadline())
	router.Use(middleware.SecurityHeaders())

	router.Get("/healthz", handlers.Healthz)

	router.Use(middleware.TrackActivity())

	if config.MetricsEnabled() {
		router.Use(metrics.Middleware("http"))
	}

	if config.RateLimitEnabled() {
		router.Use(limiter.New(limiter.Config{
			Max:        config.RateLimitMax(),
			Expiration: time.Duration(config.RateLimitWindowSec()) * time.Second,
			LimitReached: func(c *fiber.Ctx) error {
				return response.Error(c, fiber.StatusTooManyRequests, "Rate limit exceeded")
			},
		}))
	}

	router.Get("/status", handlers.Status)

	adminGroup := router.Group("/admin", middleware.RequireAdminToken(), middleware.LimitBody(middleware.MaxJSONBodyBytes))
	adminGroup.Get("/buckets", admin.ListBuckets)
	adminGroup.Put("/buckets/:bucket", admin.CreateBucket)
	adminGroup.Get("/buckets/:bucket", admin.GetBucket)
	adminGroup.Delete("/buckets/:bucket", admin.DeleteBucket)
	adminGroup.Put("/buckets/:bucket/quota", admin.UpdateQuota)
	adminGroup.Put("/buckets/:bucket/versioning", admin.UpdateVersioning)
	adminGroup.Put("/buckets/:bucket/public", admin.UpdatePublic)
	adminGroup.Post("/buckets/:bucket/tokens", admin.CreateToken)
	adminGroup.Get("/buckets/:bucket/tokens", admin.ListTokens)
	adminGroup.Delete("/buckets/:bucket/tokens/:id", admin.DeleteToken)
	adminGroup.Post("/s3keys", admin.CreateS3Key)
	adminGroup.Get("/s3keys", admin.ListS3Keys)
	adminGroup.Patch("/s3keys/:id", admin.UpdateS3Key)
	adminGroup.Delete("/s3keys/:id", admin.DeleteS3Key)
	adminGroup.Get("/audit", admin.TailAudit)
	adminGroup.Get("/sse/keys", admin.ListSSEKeys)
	adminGroup.Post("/sse/keys/rotate", admin.RotateSSEKey)
	adminGroup.Post("/kms/keys", admin.CreateKMSKey)
	adminGroup.Get("/kms/keys", admin.ListKMSKeys)
	adminGroup.Get("/kms/keys/:id", admin.GetKMSKey)
	adminGroup.Post("/kms/keys/:id/enable", admin.EnableKMSKey)
	adminGroup.Post("/kms/keys/:id/disable", admin.DisableKMSKey)
	adminGroup.Post("/kms/keys/:id/rotate", admin.RotateKMSKey)
	adminGroup.Post("/kms/rewrap", admin.StartKMSRewrap)
	adminGroup.Get("/kms/rewrap", admin.GetKMSRewrap)
	adminGroup.Post("/lifecycle/run", admin.RunLifecycle)
	adminGroup.Get("/notify/status", admin.NotifyStatus)
	adminGroup.Get("/cluster/status", admin.ClusterStatus)
	adminGroup.Get("/cluster/layout", admin.ClusterLayoutGet)
	adminGroup.Put("/cluster/layout", admin.ClusterLayoutApply)
	adminGroup.Delete("/cluster/node/:id", admin.ClusterNodeRemove)
	adminGroup.Post("/cluster/node/:id/drain", admin.ClusterNodeDrain)
	adminGroup.Post("/cluster/anti-entropy/run", admin.ClusterAntiEntropyRun)
	adminGroup.Post("/cluster/deep-scrub/run", admin.ClusterDeepScrubRun)
	adminGroup.Get("/cluster/secret/status", admin.ClusterSecretStatus)
	adminGroup.Put("/buckets/:bucket/encryption", admin.PutBucketEncryption)
	adminGroup.Get("/buckets/:bucket/encryption", admin.GetBucketEncryption)
	adminGroup.Delete("/buckets/:bucket/encryption", admin.DeleteBucketEncryption)
	adminGroup.Put("/buckets/:bucket/object-lock", admin.PutBucketObjectLock)
	adminGroup.Get("/buckets/:bucket/object-lock", admin.GetBucketObjectLock)
	adminGroup.Put("/buckets/:bucket/website", admin.PutBucketWebsite)
	adminGroup.Get("/buckets/:bucket/website", admin.GetBucketWebsite)
	adminGroup.Delete("/buckets/:bucket/website", admin.DeleteBucketWebsite)
	adminGroup.Put("/buckets/:bucket/logging", admin.PutBucketLogging)
	adminGroup.Get("/buckets/:bucket/logging", admin.GetBucketLogging)
	adminGroup.Delete("/buckets/:bucket/logging", admin.DeleteBucketLogging)
	adminGroup.Put("/buckets/:bucket/tagging", admin.PutBucketTagging)
	adminGroup.Get("/buckets/:bucket/tagging", admin.GetBucketTagging)
	adminGroup.Delete("/buckets/:bucket/tagging", admin.DeleteBucketTagging)
	adminGroup.Put("/buckets/:bucket/cors", admin.PutBucketCORS)
	adminGroup.Get("/buckets/:bucket/cors", admin.GetBucketCORS)
	adminGroup.Delete("/buckets/:bucket/cors", admin.DeleteBucketCORS)
	adminGroup.Put("/buckets/:bucket/lifecycle", admin.PutBucketLifecycleAdmin)
	adminGroup.Get("/buckets/:bucket/lifecycle", admin.GetBucketLifecycleAdmin)
	adminGroup.Delete("/buckets/:bucket/lifecycle", admin.DeleteBucketLifecycleAdmin)
	adminGroup.Put("/buckets/:bucket/policy", admin.PutBucketPolicy)
	adminGroup.Get("/buckets/:bucket/policy", admin.GetBucketPolicy)
	adminGroup.Delete("/buckets/:bucket/policy", admin.DeleteBucketPolicy)
	adminGroup.Put("/buckets/:bucket/public-access-block", admin.PutPublicAccessBlock)
	adminGroup.Get("/buckets/:bucket/public-access-block", admin.GetPublicAccessBlock)
	adminGroup.Delete("/buckets/:bucket/public-access-block", admin.DeletePublicAccessBlock)
	adminGroup.Post("/buckets/:bucket/remote-targets", admin.AddRemoteTarget)
	adminGroup.Get("/buckets/:bucket/remote-targets", admin.ListRemoteTargets)
	adminGroup.Delete("/buckets/:bucket/remote-targets/:id", admin.RemoveRemoteTarget)
	adminGroup.Put("/buckets/:bucket/replication", admin.PutBucketReplication)
	adminGroup.Get("/buckets/:bucket/replication", admin.GetBucketReplication)
	adminGroup.Delete("/buckets/:bucket/replication", admin.DeleteBucketReplication)
	adminGroup.Post("/buckets/:bucket/replication/resync", admin.ResyncBucketReplication)
	adminGroup.Get("/replication/status", admin.ReplicationStatus)

	router.Get("/:bucket", middleware.RequireAuth(auth.PermRead), handlers.ListObjects)
	router.Get("/:bucket/*", middleware.RequireAuth(auth.PermRead), handlers.Download)
	router.Put("/:bucket/*", middleware.RequireAuth(auth.PermWrite), handlers.Upload)
	router.Post("/:bucket/*", middleware.RequireAuth(auth.PermWrite), middleware.LimitBody(middleware.MaxJSONBodyBytes), handlers.PostObject)
	router.Delete("/:bucket/*", middleware.RequireAuth(auth.PermDelete), handlers.Delete)

	router.Hooks().OnListen(func(data fiber.ListenData) error {
		log.Info().Msgf("Started web server on %s:%s", data.Host, data.Port)
		return nil
	})

	return router
}
