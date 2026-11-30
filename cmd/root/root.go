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
	configCmd "github.com/sowahq/hangar/cmd/config"
	"github.com/sowahq/hangar/cmd/healthcheck"
	kmsCmd "github.com/sowahq/hangar/cmd/kms"
	"github.com/sowahq/hangar/cmd/s3keys"
	scrubcmd "github.com/sowahq/hangar/cmd/scrub"
	sseCmd "github.com/sowahq/hangar/cmd/sse"
	statusCmd "github.com/sowahq/hangar/cmd/status"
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
	"github.com/sowahq/hangar/internal/service/auth"
	"github.com/sowahq/hangar/internal/service/events"
	gcService "github.com/sowahq/hangar/internal/service/gc"
	lifecycleService "github.com/sowahq/hangar/internal/service/lifecycle"
	metricsService "github.com/sowahq/hangar/internal/service/metrics"
	"github.com/sowahq/hangar/internal/service/notify"
	"github.com/sowahq/hangar/internal/service/object"
	"github.com/sowahq/hangar/internal/service/replication"
	scrubService "github.com/sowahq/hangar/internal/service/scrub"
	"github.com/sowahq/hangar/internal/service/sse"
	ssebackend "github.com/sowahq/hangar/internal/service/sse/backend"
	"github.com/sowahq/hangar/internal/storage"
	"github.com/urfave/cli/v2"
)

const (
	shutdownTimeout       = 25 * time.Second
	notifyMetricsInterval = 15 * time.Second
)

func observeNotify(st notify.TargetStatus) {
	metricsService.ObserveNotify(st.ID, st.Backlog, st.OldestPendingSeconds)
}

func observeReplication(st replication.TargetStatus) {
	metricsService.ObserveReplication(metricsService.ReplicationSample{
		Bucket:               st.Bucket,
		Target:               st.Target,
		Backlog:              st.Backlog,
		OldestPendingSeconds: st.OldestPendingSeconds,
		PendingDeletes:       st.PendingDeletes,
		Completed:            st.Completed,
		Failed:               st.Failed,
		SkippedSSEC:          st.SkippedSSEC,
		BytesSent:            st.BytesSent,
	})
}

func replicationConfig() replication.Config {
	cfg := replication.Config{
		Concurrency:  config.ReplicationConcurrency(),
		Saturated:    storage.IngestSaturated,
		QueueLimit:   config.ReplicationQueueLimit(),
		HealInterval: config.ReplicationHealInterval(),
	}
	if config.MetricsEnabled() {
		cfg.MetricsInterval = notifyMetricsInterval
		cfg.Observe = observeReplication
		cfg.Forget = metricsService.ForgetReplication
	}
	return cfg
}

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
				Name:        "sse",
				Usage:       "Manage SSE-S3 encryption keys",
				Subcommands: sseCmd.Commands(),
			},
			{
				Name:        "kms",
				Usage:       "Manage SSE-KMS keys",
				Subcommands: kmsCmd.Commands(),
			},
			{
				Name:        "audit",
				Usage:       "Inspect the audit log",
				Subcommands: auditCmd.Commands(),
			},
			statusCmd.Command(),
			healthcheck.Command(),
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
				Name:        "config",
				Usage:       "Write, validate and inspect the configuration",
				Subcommands: configCmd.Commands(),
			},
			{
				Name:  "server",
				Usage: "Start the object storage server",
				Flags: []cli.Flag{
					&cli.StringFlag{
						Name:    "config",
						Usage:   "Path to the optional configuration file",
						Aliases: []string{"c"},
						Value:   "config.toml",
					},
				},
				Action: func(c *cli.Context) error {
					configPath := c.String("config")

					applyMemoryLimit()

					var startup cleanupStack
					startupComplete := false
					defer func() {
						if !startupComplete {
							startup.run()
						}
					}()

					if err := config.StartServer(configPath); err != nil {
						log.Error().Err(err).Msg("Failed to load configuration.")
						return err
					}
					startup.push(func() {
						if err := database.Close(); err != nil {
							log.Error().Err(err).Msg("Failed to close database")
						}
					})

					if err := os.MkdirAll(config.ServerConfig().DataDirectory, 0755); err != nil {
						log.Error().Err(err).Msg("Failed to create data directory.")
						return fmt.Errorf("create data directory %s: %w", config.ServerConfig().DataDirectory, err)
					}

					if err := os.MkdirAll(config.ChunksPath(), 0755); err != nil {
						log.Error().Err(err).Msg("Failed to create chunks directory.")
						return fmt.Errorf("create chunks directory %s: %w", config.ChunksPath(), err)
					}

					log.Debug().Msgf("Created data directory: %s", config.ServerConfig().DataDirectory)

					if err := migrateEscapedObjectKeys(); err != nil {
						log.Error().Err(err).Msg("Failed to migrate escaped object keys.")
						return err
					}

					if err := purgeBucketTokens(); err != nil {
						log.Error().Err(err).Msg("Failed to purge legacy bucket tokens.")
						return err
					}

					if err := prepareUsageCounters(); err != nil {
						log.Error().Err(err).Msg("Failed to prepare bucket usage counters.")
						return err
					}

					outbox, err := events.Open(database.LocalStore())
					if err != nil {
						log.Error().Err(err).Msg("Failed to open the object event outbox.")
						return err
					}
					events.Install(outbox)

					notifier, err := notify.New(outbox, notify.Config{
						Webhooks:    config.NotifyWebhooks(),
						Concurrency: config.NotifyConcurrency(),
						Region:      config.S3Region(),
						Saturated:   storage.IngestSaturated,
					})
					if err != nil {
						log.Error().Err(err).Msg("Failed to start event notifications.")
						return err
					}
					replicator, err := replication.New(outbox, replicationConfig())
					if err != nil {
						log.Error().Err(err).Msg("Failed to start bucket replication.")
						return err
					}
					if err := outbox.RetainConsumers(append(notifier.ConsumerNames(), replicator.ConsumerNames()...)); err != nil {
						log.Error().Err(err).Msg("Failed to drop stale event consumers.")
						return err
					}
					notify.Install(notifier)
					replication.Install(replicator)

					if err := sse.Bootstrap(config.MasterKey()); err != nil {
						log.Error().Err(err).Msg("Failed to bootstrap sse keyring.")
						return err
					}

					kmsBackend, err := ssebackend.FromConfig(config.KMS())
					if err != nil {
						log.Error().Err(err).Msg("Failed to open the KMS backend.")
						return err
					}
					sse.Install(kmsBackend)
					probeKMS(kmsBackend)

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
						startup.push(func() {
							if err := audit.Close(); err != nil {
								log.Error().Err(err).Msg("Failed to close audit log")
							}
						})

						audit.Record(audit.Event{
							ActorType: audit.ActorTypeSystem,
							Action:    "server.start",
						})
					}

					if config.MetricsEnabled() {
						metricsService.Init()
					}

					ctx, cancel := context.WithCancel(context.Background())
					startup.push(cancel)

					var jobs backgroundJobs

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
							return terr
						}

						var err error
						clusterRuntime, err = cluster.Start(ctx, cluster.Config{
							NodeID:         cluster.NodeID(config.ClusterNodeID()),
							Listen:         config.ClusterBindAddr(),
							Seeds:          config.ClusterSeeds(),
							Zone:           config.ClusterZone(),
							Capacity:       config.ClusterCapacity(),
							Tags:           config.ClusterTags(),
							Secret:         config.ClusterSharedSecret(),
							PreviousSecret: config.ClusterPreviousSharedSecret(),
							HeartbeatMS:    int(config.ClusterHeartbeat().Milliseconds()),
							ECData:         config.ECDataShards(),
							ECParity:       config.ECParityShards(),
							TLSServer:      tlsServer,
							TLSClient:      tlsClient,
						})
						if err != nil {
							log.Error().Err(err).Msg("Failed to start cluster runtime.")
							return err
						}
						startup.push(clusterRuntime.Stop)

						if err := clusterRuntime.Bootstrap(ctx, config.ClusterSeeds()); err != nil {
							log.Error().Err(err).Msg("Failed to bootstrap cluster.")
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
							jobs.Go(func() {
								cl.StartMetricsSampler(ctx, 5*time.Second, func(vv, lv uint64, alive, total int, leader bool) {
									metricsService.ObserveCluster(vv, lv, alive, total, leader, ecData, ecParity)
								})
							})
						}

						jobs.Go(func() { clusterRuntime.StartAntiEntropy(ctx, time.Hour) })
						jobs.Go(func() { clusterRuntime.StartCatchupLoop(ctx, 15*time.Second) })

						jobs.Go(func() {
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
						})

						log.Info().
							Str("node_id", config.ClusterNodeID()).
							Str("listen", clusterRuntime.Addr()).
							Int("seeds", len(config.ClusterSeeds())).
							Uint64("layout_version", clusterRuntime.Cluster.LayoutVersion()).
							Msg("Cluster runtime started")
					}

					accesslog.Start()
					jobs.Schedule(ctx, gcService.StartScheduledGC)
					jobs.Schedule(ctx, scrubService.StartScheduledScrub)
					jobs.Schedule(ctx, lifecycleService.StartScheduled)
					jobs.Schedule(ctx, object.StartObjectHashBackfill)
					jobs.Schedule(ctx, storage.StartIdleMemoryRelease)

					lifecycleRunner := lifecycleService.StartRunner(ctx)

					rewrapper, rewrapErr := object.StartKMSRewrapper(ctx)
					if rewrapErr != nil {
						log.Warn().Err(rewrapErr).Msg("Failed to resume the KMS rewrap job.")
					}
					if config.MetricsEnabled() {
						jobs.Schedule(ctx, metricsService.StartDiskSampler)
					}
					if notifier.HasTargets() {
						jobs.Go(func() { notifier.Run(ctx) })
					}
					if notifier.HasTargets() && config.MetricsEnabled() {
						jobs.Go(func() { notifier.SampleMetrics(ctx, notifyMetricsInterval, observeNotify) })
					}
					replicator.Start(ctx)

					signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
					defer stopSignals()

					httpRouter := http.Router()
					httpErr := make(chan error, 1)
					go func() {
						httpErr <- http.Listen(httpRouter, config.ServerConfig().API.BindAddr)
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

					startupComplete = true

					select {
					case <-signalCtx.Done():
						log.Info().Msg("Shutdown signal received")
					case err := <-httpErr:
						log.Error().Err(err).Msg("HTTP server exited unexpectedly")
					case err := <-s3Err:
						log.Error().Err(err).Msg("S3 server exited unexpectedly")
					case err := <-metricsErr:
						log.Error().Err(err).Msg("Metrics server exited unexpectedly")
					case err := <-pprofErr:
						log.Error().Err(err).Msg("pprof server exited unexpectedly")
					}

					forceExit := make(chan os.Signal, 1)
					signal.Notify(forceExit, os.Interrupt, syscall.SIGTERM)
					defer signal.Stop(forceExit)
					stopSignals()

					shutdownFinished := make(chan struct{})
					defer close(shutdownFinished)
					go exitOnSecondSignal(forceExit, shutdownFinished, os.Exit)

					log.Info().Dur("timeout", shutdownTimeout).Msg("Shutting down Hangar...")

					shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), shutdownTimeout)
					defer cancelShutdown()

					listenersStopped := stopConcurrently(shutdownCtx, listenerStops(httpRouter, metricsApp, pprofSrv))

					if s3Router != nil {
						if err := s3Router.ShutdownWithTimeout(shutdownTimeout); err != nil {
							log.Error().Err(err).Msg("S3 server shutdown error")
						}
					}

					shutdownErr := drainThenClose(shutdownCtx, []shutdownStep{
						{name: "listeners", run: listenersStopped},
						{name: "access log", run: func(stepCtx context.Context) error { return waitWithin(stepCtx, accesslog.Stop) }},
						{name: "background jobs", run: func(stepCtx context.Context) error {
							cancel()
							return jobs.Wait(stepCtx)
						}},
						{name: "lifecycle run", run: func(stepCtx context.Context) error { return waitWithin(stepCtx, lifecycleRunner.Wait) }},
						{name: "kms rewrap", run: func(stepCtx context.Context) error { return waitWithin(stepCtx, rewrapper.Wait) }},
						{name: "replication", run: func(stepCtx context.Context) error { return waitWithin(stepCtx, replicator.Wait) }},
						{name: "cluster runtime", run: func(stepCtx context.Context) error { return waitWithin(stepCtx, clusterRuntime.Stop) }},
					}, database.Close)

					if audit.Enabled() {
						audit.Record(audit.Event{
							ActorType: audit.ActorTypeSystem,
							Action:    "server.stop",
						})

						if err := audit.Close(); err != nil {
							log.Error().Err(err).Msg("Failed to close audit log")
						}
					}

					if shutdownErr != nil {
						log.Error().Err(shutdownErr).Msg("Hangar stopped without a clean shutdown")
						return shutdownErr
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

func listenerStops(httpRouter, metricsApp *fiber.App, pprofSrv *nethttp.Server) []namedStop {
	stops := []namedStop{{name: "HTTP server", stop: httpRouter.ShutdownWithContext}}
	if metricsApp != nil {
		stops = append(stops, namedStop{name: "metrics server", stop: metricsApp.ShutdownWithContext})
	}
	if pprofSrv != nil {
		stops = append(stops, namedStop{name: "pprof server", stop: pprofSrv.Shutdown})
	}
	return stops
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

func purgeBucketTokens() error {
	purged, err := auth.PurgeBucketTokens(database.LocalStore())
	if err != nil {
		return err
	}

	if purged > 0 {
		log.Info().Int("tokens", purged).Msg("Deleted legacy bucket tokens: the native data plane they authorised is gone, use S3 keys instead.")
	}

	return nil
}

func prepareUsageCounters() error {
	if config.ClusterEnabled() {
		return storage.InvalidateUsageCounters()
	}
	return storage.BackfillUsageCounters()
}

const kmsProbeTimeout = 5 * time.Second

func probeKMS(b sse.Backend) {
	if b.Name() == sse.LocalBackendName {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), kmsProbeTimeout)
	defer cancel()

	_, err := b.KeyStatus(ctx, b.DefaultKeyID())
	switch {
	case err == nil:
		log.Info().Str("backend", b.Name()).Str("default_key", b.DefaultKeyID()).Msg("KMS backend reachable.")
	case errors.Is(err, sse.ErrKMSKeyNotFound):
		log.Info().Str("backend", b.Name()).Str("default_key", b.DefaultKeyID()).Msg("KMS backend reachable; the default key is created on first use.")
	default:
		log.Warn().Err(err).Str("backend", b.Name()).Msg("KMS backend unreachable at startup; encrypted reads and writes fail until it answers.")
	}
}
