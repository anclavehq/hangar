package root

import (
	"context"
	"errors"
	"fmt"
	nethttp "net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/phuslu/log"
	auditCmd "github.com/sowahq/hangar/cmd/audit"
	"github.com/sowahq/hangar/cmd/backup"
	"github.com/sowahq/hangar/cmd/bucket"
	clusterCmd "github.com/sowahq/hangar/cmd/cluster"
	"github.com/sowahq/hangar/cmd/s3keys"
	scrubcmd "github.com/sowahq/hangar/cmd/scrub"
	sseCmd "github.com/sowahq/hangar/cmd/sse"
	statusCmd "github.com/sowahq/hangar/cmd/status"
	"github.com/sowahq/hangar/cmd/tokens"
	"github.com/sowahq/hangar/internal/api/http"
	metricsRouter "github.com/sowahq/hangar/internal/api/metrics"
	pprofServer "github.com/sowahq/hangar/internal/api/pprof"
	"github.com/sowahq/hangar/internal/api/s3"
	"github.com/sowahq/hangar/internal/cluster"
	"github.com/sowahq/hangar/internal/config"
	"github.com/sowahq/hangar/internal/database"
	"github.com/sowahq/hangar/internal/memlimit"
	"github.com/sowahq/hangar/internal/service/accesslog"
	"github.com/sowahq/hangar/internal/service/audit"
	gcService "github.com/sowahq/hangar/internal/service/gc"
	lifecycleService "github.com/sowahq/hangar/internal/service/lifecycle"
	metricsService "github.com/sowahq/hangar/internal/service/metrics"
	"github.com/sowahq/hangar/internal/service/object"
	scrubService "github.com/sowahq/hangar/internal/service/scrub"
	"github.com/sowahq/hangar/internal/service/sse"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/urfave/cli/v2"
)

const shutdownTimeout = 30 * time.Second

func applyMemoryLimit() {
	memlimit.ApplyGCPercent()

	result, err := memlimit.Apply(memlimit.CgroupRoot)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to detect the container memory limit; Go soft memory limit left unset.")
		return
	}
	if result.Source != memlimit.SourceCgroup {
		return
	}

	log.Info().
		Int64("cgroup_limit_bytes", result.CgroupLimit).
		Int64("soft_limit_bytes", result.Limit).
		Msg("Go soft memory limit derived from the container memory limit")
}

func Execute() {
	app := &cli.App{
		Name:        "hangar",
		Description: "Object Storage CLI",
		Commands: []*cli.Command{
			{
				Name:        "bucket",
				Usage:       "Manage buckets",
				Subcommands: bucket.Commands(),
			},
			{
				Name:        "s3keys",
				Usage:       "Manage S3 access keys",
				Subcommands: s3keys.Commands(),
			},
			{
				Name:        "tokens",
				Usage:       "Manage bucket access tokens",
				Subcommands: tokens.Commands(),
			},
			{
				Name:        "sse",
				Usage:       "Manage SSE-S3 encryption keys",
				Subcommands: sseCmd.Commands(),
			},
			{
				Name:        "audit",
				Usage:       "Inspect the audit log",
				Subcommands: auditCmd.Commands(),
			},
			statusCmd.Command(),
			{
				Name:        "backup",
				Usage:       "Create and restore data backups",
				Subcommands: backup.Commands(),
			},
			{
				Name:        "scrub",
				Usage:       "Verify chunk integrity (re-hash, quarantine corrupt)",
				Subcommands: scrubcmd.Commands(),
			},
			{
				Name:        "cluster",
				Usage:       "Inspect and manage cluster state",
				Subcommands: clusterCmd.Commands(),
			},
			{
				Name:  "server",
				Usage: "Start the object storage server",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:    "config",
						Usage:   "Path to the configuration file",
						Aliases: []string{"c"},
						Value:   "config.toml",
					},
				},
				Action: func(c *cli.Context) error {
					configPath := c.String("config")

					log.Info().Msgf("Starting Hangar server with config file: %s", configPath)

					applyMemoryLimit()

					if err := config.LoadServerConfig(configPath); err != nil {
						log.Error().Err(err).Msg("Failed to load configuration.")
						return err
					}

					if err := os.MkdirAll(config.ServerConfig().DataDirectory, 0755); err != nil {
						log.Error().Err(err).Msg("Failed to create data directory.")
					}

					if err := os.MkdirAll(config.ChunksPath(), 0755); err != nil {
						log.Error().Err(err).Msg("Failed to create chunks directory.")
					}

					log.Debug().Msgf("Created data directory: %s", config.ServerConfig().DataDirectory)

					if err := migrateEscapedObjectKeys(); err != nil {
						log.Error().Err(err).Msg("Failed to migrate escaped object keys.")
						return err
					}

					if err := sse.Bootstrap(config.MasterKey()); err != nil {
						log.Error().Err(err).Msg("Failed to bootstrap sse keyring.")
						return err
					}

					if config.AuditEnabled() {
						if err := audit.Init(audit.Options{
							Enabled:       true,
							Path:          config.AuditPath(),
							MaxSizeBytes:  config.AuditMaxSizeBytes(),
							MaxBackups:    config.AuditMaxBackups(),
							RetentionDays: config.AuditRetentionDays(),
						}); err != nil {
							log.Error().Err(err).Msg("Failed to init audit log.")
							return err
						}

						audit.Record(audit.Event{
							ActorType: audit.ActorTypeSystem,
							Action:    "server.start",
						})
					}

					httpRouter := http.Router()
					httpErr := make(chan error, 1)
					go func() {
						addr := config.ServerConfig().API.BindAddr
						if config.TLSEnabled() {
							httpErr <- httpRouter.ListenTLS(addr, config.TLSCertFile(), config.TLSKeyFile())
						} else {
							httpErr <- httpRouter.Listen(addr)
						}
					}()

					var s3Router *fiber.App
					s3Err := make(chan error, 1)
					if config.S3Enabled() {
						s3Router = s3.Router()
						go func() {
							s3Err <- s3.Listen(s3Router, config.S3BindAddr())
						}()
					}

					var metricsApp *fiber.App
					metricsErr := make(chan error, 1)
					if config.MetricsEnabled() {
						metricsService.Init()
						metricsApp = metricsRouter.Router()
						go func() {
							metricsErr <- metricsApp.Listen(config.MetricsBindAddr())
						}()
					}

					var pprofSrv *nethttp.Server
					pprofErr := make(chan error, 1)
					if config.PprofEnabled() {
						pprofSrv = pprofServer.NewServer()
						go func() {
							if err := pprofSrv.ListenAndServe(); !errors.Is(err, nethttp.ErrServerClosed) {
								pprofErr <- fmt.Errorf("pprof listener %s: %w", pprofSrv.Addr, err)
							}
						}()
						log.Warn().Str("addr", pprofSrv.Addr).Msg("pprof profiling endpoints enabled")
					}

					ctx, cancel := context.WithCancel(context.Background())

					var clusterRuntime *cluster.Runtime
					if config.ClusterEnabled() {
						tlsServer, tlsClient, terr := cluster.BuildTLSConfigs(cluster.TLSOptions{
							CertFile:   config.ClusterTLSCert(),
							KeyFile:    config.ClusterTLSKey(),
							CAFile:     config.ClusterTLSCA(),
							ServerName: config.ClusterTLSServerName(),
						})
						if terr != nil {
							log.Error().Err(terr).Msg("Failed to load cluster TLS configuration.")
							cancel()
							return terr
						}

						var err error
						clusterRuntime, err = cluster.Start(ctx, cluster.Config{
							NodeID:         cluster.NodeID(config.ClusterNodeID()),
							Listen:         config.ClusterListen(),
							Seeds:          config.ClusterSeeds(),
							Zone:           config.ClusterZone(),
							Capacity:       config.ClusterCapacity(),
							Tags:           config.ClusterTags(),
							Secret:         config.ClusterSharedSecret(),
							PreviousSecret: config.ClusterPreviousSharedSecret(),
							HeartbeatMS:    config.HeartbeatMS(),
							ECData:         config.ECDataShards(),
							ECParity:       config.ECParityShards(),
							TLSServer:      tlsServer,
							TLSClient:      tlsClient,
						})
						if err != nil {
							log.Error().Err(err).Msg("Failed to start cluster runtime.")
							cancel()
							return err
						}

						if err := clusterRuntime.Bootstrap(ctx, config.ClusterSeeds()); err != nil {
							log.Error().Err(err).Msg("Failed to bootstrap cluster.")
							clusterRuntime.Stop()
							cancel()
							return err
						}

						storage.SetMetadataStore(cluster.NewClusteredMetadataStore(clusterRuntime.Cluster, clusterRuntime.Pool))
						storage.SetChunkStore(cluster.NewClusteredChunkStore(clusterRuntime.Cluster, clusterRuntime.Pool))

						cl := clusterRuntime.Cluster
						gcService.SetClusterLeaderCheck(cl.IsGCLeader)
						scrubService.SetClusterLeaderCheck(cl.IsGCLeader)
						lifecycleService.SetClusterLeaderCheck(cl.IsGCLeader)

						if config.MetricsEnabled() {
							ecData := config.ECDataShards()
							ecParity := config.ECParityShards()
							go cl.StartMetricsSampler(ctx, 5*time.Second, func(vv, lv uint64, alive, total int, leader bool) {
								metricsService.ObserveCluster(vv, lv, alive, total, leader, ecData, ecParity)
							})
						}

						go clusterRuntime.StartAntiEntropy(ctx, time.Hour)
						go clusterRuntime.StartCatchupLoop(ctx, 15*time.Second)

						go func() {
							syncCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
							defer cancel()
							count, err := clusterRuntime.BootstrapPeerSync(syncCtx, 30, time.Second)
							if err != nil {
								log.Warn().Err(err).Msg("Cluster bootstrap sync error.")
								return
							}
							if count > 0 {
								log.Info().Int("entries", count).Msg("Cluster bootstrap synced replicated KV from peer.")
							}
						}()

						log.Info().
							Str("node_id", config.ClusterNodeID()).
							Str("listen", clusterRuntime.Addr()).
							Int("seeds", len(config.ClusterSeeds())).
							Uint64("layout_version", clusterRuntime.Cluster.LayoutVersion()).
							Msg("Cluster runtime started")
					}

					accesslog.Start()
					gcDone := make(chan struct{})
					go gcService.StartScheduledGC(ctx, gcDone)

					scrubDone := make(chan struct{})
					go scrubService.StartScheduledScrub(ctx, scrubDone)

					lifecycleDone := make(chan struct{})
					go lifecycleService.StartScheduled(ctx, lifecycleDone)

					objectHashDone := make(chan struct{})
					go object.StartObjectHashBackfill(ctx, objectHashDone)

					memoryReleaseDone := make(chan struct{})
					go storage.StartIdleMemoryRelease(ctx, memoryReleaseDone)

					diskDone := make(chan struct{})
					if config.MetricsEnabled() {
						go metricsService.StartDiskSampler(ctx, diskDone)
					} else {
						close(diskDone)
					}

					osSignal := make(chan os.Signal, 1)
					signal.Notify(osSignal, os.Interrupt, syscall.SIGTERM)

					select {
					case sig := <-osSignal:
						log.Info().Str("signal", sig.String()).Msg("Shutdown signal received")
					case err := <-httpErr:
						log.Error().Err(err).Msg("HTTP server exited unexpectedly")
					case err := <-s3Err:
						log.Error().Err(err).Msg("S3 server exited unexpectedly")
					case err := <-metricsErr:
						log.Error().Err(err).Msg("Metrics server exited unexpectedly")
					case err := <-pprofErr:
						log.Error().Err(err).Msg("pprof server exited unexpectedly")
					}

					log.Info().Dur("timeout", shutdownTimeout).Msg("Shutting down Hangar...")

					if err := httpRouter.ShutdownWithTimeout(shutdownTimeout); err != nil {
						log.Error().Err(err).Msg("HTTP server shutdown error")
					}
					if s3Router != nil {
						if err := s3Router.ShutdownWithTimeout(shutdownTimeout); err != nil {
							log.Error().Err(err).Msg("S3 server shutdown error")
						}
					}
					if metricsApp != nil {
						if err := metricsApp.ShutdownWithTimeout(shutdownTimeout); err != nil {
							log.Error().Err(err).Msg("Metrics server shutdown error")
						}
					}
					if pprofSrv != nil {
						if err := pprofSrv.Close(); err != nil {
							log.Error().Err(err).Msg("pprof server shutdown error")
						}
					}

					cancel()

					if clusterRuntime != nil {
						clusterRuntime.Stop()
					}

					accesslog.Stop()
					select {
					case <-gcDone:
					case <-time.After(shutdownTimeout):
						log.Warn().Msg("GC goroutine did not exit within timeout")
					}
					select {
					case <-scrubDone:
					case <-time.After(shutdownTimeout):
						log.Warn().Msg("Scrub goroutine did not exit within timeout")
					}
					select {
					case <-lifecycleDone:
					case <-time.After(shutdownTimeout):
						log.Warn().Msg("Lifecycle goroutine did not exit within timeout")
					}
					select {
					case <-memoryReleaseDone:
					case <-time.After(shutdownTimeout):
						log.Warn().Msg("Idle memory release did not exit within timeout")
					}
					select {
					case <-objectHashDone:
					case <-time.After(shutdownTimeout):
						log.Warn().Msg("Object hash backfill did not exit within timeout")
					}
					select {
					case <-diskDone:
					case <-time.After(shutdownTimeout):
						log.Warn().Msg("Disk sampler did not exit within timeout")
					}

					if audit.Enabled() {
						audit.Record(audit.Event{
							ActorType: audit.ActorTypeSystem,
							Action:    "server.stop",
						})

						if err := audit.Close(); err != nil {
							log.Error().Err(err).Msg("Failed to close audit log")
						}
					}

					if err := database.Close(); err != nil {
						log.Error().Err(err).Msg("Failed to close database")
					}

					log.Info().Msg("Hangar stopped")
					return nil
				},
			},
		},
	}
	err := app.Run(os.Args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "\nERROR: %v\n", err)
		os.Exit(1)
	}
}

func migrateEscapedObjectKeys() error {
	if config.ClusterEnabled() {
		log.Info().Msg("Cluster mode: legacy percent-escaped object keys are not migrated and keep their escaped names.")
		return nil
	}

	stats, err := storage.MigrateEscapedObjectKeys()
	if err != nil {
		return err
	}

	if stats.Migrated > 0 {
		log.Info().Int("migrated", stats.Migrated).Int("collisions", stats.Collisions).Msg("Decoded legacy percent-escaped object keys.")
	}

	return nil
}
