package metrics

import (
	"strconv"
	"sync"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/adaptor"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	registry *prometheus.Registry

	requestsTotal   *prometheus.CounterVec
	requestDuration *prometheus.HistogramVec
	inflightGauge   *prometheus.GaugeVec

	gcLastTick    prometheus.Gauge
	gcDeleted     prometheus.Counter
	gcFreedBytes  prometheus.Counter
	gcOrphan      prometheus.Gauge
	gcTotalChunks prometheus.Gauge

	scrubLastTick     prometheus.Gauge
	scrubCorrupted    prometheus.Counter
	scrubQuarantined  prometheus.Counter
	scrubMissingFiles prometheus.Gauge
	scrubDanglingRefs prometheus.Gauge
	scrubBytesScanned prometheus.Counter

	diskFreeBytes     prometheus.Gauge
	diskTotalBytes    prometheus.Gauge
	nodeUsedBytes     prometheus.Gauge
	nodeMaxBytesGauge prometheus.Gauge

	multipartInflight prometheus.Gauge

	driveOnline      *prometheus.GaugeVec
	driveFreeBytes   *prometheus.GaugeVec
	driveTotalBytes  *prometheus.GaugeVec
	ecDegradedChunks prometheus.Gauge

	metadataCopyOnline *prometheus.GaugeVec
	metadataCopyLag    *prometheus.GaugeVec

	notifyBacklog       *prometheus.GaugeVec
	notifyOldestPending *prometheus.GaugeVec

	replicationBacklog        *prometheus.GaugeVec
	replicationOldestPending  *prometheus.GaugeVec
	replicationPendingDeletes *prometheus.GaugeVec
	replicationCompleted      *prometheus.CounterVec
	replicationFailed         *prometheus.CounterVec
	replicationSkippedSSEC    *prometheus.CounterVec
	replicationBytesSent      *prometheus.CounterVec

	replicationMu   sync.Mutex
	replicationSeen map[replicationSeries]replicationTotals

	clusterViewVersion    prometheus.Gauge
	clusterLayoutVersion  prometheus.Gauge
	clusterAlivePeers     prometheus.Gauge
	clusterTotalPeers     prometheus.Gauge
	clusterGCLeader       prometheus.Gauge
	clusterECDataShards   prometheus.Gauge
	clusterECParityShards prometheus.Gauge

	initOnce sync.Once
)

func Init() {
	initOnce.Do(func() {
		registry = prometheus.NewRegistry()

		requestsTotal = prometheus.NewCounterVec(
			prometheus.CounterOpts{
				Namespace: "hangar",
				Name:      "requests_total",
				Help:      "Total HTTP requests handled, labeled by api, method and status.",
			},
			[]string{"api", "method", "status"},
		)

		requestDuration = prometheus.NewHistogramVec(
			prometheus.HistogramOpts{
				Namespace: "hangar",
				Name:      "request_duration_seconds",
				Help:      "Request latency in seconds.",
				Buckets: []float64{
					0.001, 0.005, 0.01, 0.025, 0.05, 0.1,
					0.25, 0.5, 1, 2.5, 5, 10, 30,
				},
			},
			[]string{"api", "method", "status"},
		)

		inflightGauge = prometheus.NewGaugeVec(
			prometheus.GaugeOpts{
				Namespace: "hangar",
				Name:      "requests_inflight",
				Help:      "In-flight HTTP requests.",
			},
			[]string{"api"},
		)

		gcLastTick = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "gc",
			Name: "last_tick_seconds", Help: "Unix timestamp of last GC tick (0 if never).",
		})
		gcDeleted = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "gc",
			Name: "deleted_chunks_total", Help: "Cumulative chunks deleted by GC.",
		})
		gcFreedBytes = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "gc",
			Name: "freed_bytes_total", Help: "Cumulative bytes freed by GC.",
		})
		gcOrphan = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "gc",
			Name: "orphan_chunks", Help: "Orphan chunks observed at last GC run.",
		})
		gcTotalChunks = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "gc",
			Name: "total_chunks", Help: "Total chunks observed at last GC run.",
		})

		scrubLastTick = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "scrub",
			Name: "last_tick_seconds", Help: "Unix timestamp of last scrub tick (0 if never).",
		})
		scrubCorrupted = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "scrub",
			Name: "corrupted_total", Help: "Cumulative corrupted chunks detected.",
		})
		scrubQuarantined = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "scrub",
			Name: "quarantined_total", Help: "Cumulative chunks moved to quarantine.",
		})
		scrubMissingFiles = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "scrub",
			Name: "missing_files", Help: "Chunkrefs pointing to missing files at last scrub.",
		})
		scrubDanglingRefs = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "scrub",
			Name: "dangling_refs", Help: "Zero-valued chunkrefs at last scrub.",
		})
		scrubBytesScanned = prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "scrub",
			Name: "bytes_scanned_total", Help: "Cumulative bytes scanned during scrubs.",
		})

		diskFreeBytes = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "disk",
			Name: "free_bytes", Help: "Free bytes on data filesystem.",
		})
		diskTotalBytes = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "disk",
			Name: "total_bytes", Help: "Total bytes on data filesystem.",
		})
		nodeUsedBytes = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "disk",
			Name: "node_used_bytes", Help: "Bytes used by hangar data directory (cached).",
		})
		nodeMaxBytesGauge = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "disk",
			Name: "node_max_bytes", Help: "Configured node max bytes (0 = unlimited).",
		})

		driveOnline = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Name: "drive_online",
			Help: "1 when the drive of the drive set is online, 0 when it is offline or being refilled.",
		}, []string{"drive"})
		driveFreeBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Name: "drive_free_bytes",
			Help: "Free bytes on the filesystem of a drive of the drive set.",
		}, []string{"drive"})
		driveTotalBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Name: "drive_total_bytes",
			Help: "Total bytes on the filesystem of a drive of the drive set.",
		}, []string{"drive"})
		ecDegradedChunks = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "ec",
			Name: "degraded_chunks", Help: "Chunks stored with missing pieces, waiting for the healer.",
		})
		metadataCopyOnline = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Name: "metadata_copy_online",
			Help: "1 when the metadata copy on the drive takes every write, 0 while it is missing, stale or being rebuilt.",
		}, []string{"drive"})
		metadataCopyLag = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Name: "metadata_copy_lag",
			Help: "Metadata batches the copy on the drive is behind the mirror; 0 for a copy that takes every write.",
		}, []string{"drive"})

		multipartInflight = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar",
			Name:      "multipart_inflight",
			Help:      "Multipart uploads currently in flight.",
		})

		clusterViewVersion = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "cluster", Name: "view_version",
			Help: "Cluster membership view version (monotonic).",
		})
		clusterLayoutVersion = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "cluster", Name: "layout_version",
			Help: "Cluster layout version currently applied.",
		})
		clusterAlivePeers = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "cluster", Name: "alive_peers",
			Help: "Number of cluster peers currently Active.",
		})
		clusterTotalPeers = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "cluster", Name: "total_peers",
			Help: "Number of cluster peers configured (self included).",
		})
		clusterGCLeader = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "cluster", Name: "gc_leader",
			Help: "1 if this node is the cluster GC leader (lowest-id alive), 0 otherwise.",
		})
		clusterECDataShards = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "cluster", Name: "ec_data_shards",
			Help: "Configured erasure-coding data shards (k).",
		})
		clusterECParityShards = prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "cluster", Name: "ec_parity_shards",
			Help: "Configured erasure-coding parity shards (m).",
		})

		notifyBacklog = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "notify", Name: "backlog",
			Help: "Object events not yet processed by a notification target.",
		}, []string{"target"})
		notifyOldestPending = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "notify", Name: "oldest_pending_seconds",
			Help: "Age of the oldest object event waiting for a notification target.",
		}, []string{"target"})

		replicationLabels := []string{"bucket", "target"}
		replicationBacklog = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "replication", Name: "backlog",
			Help: "Object events not yet processed for a replication target.",
		}, replicationLabels)
		replicationOldestPending = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "replication", Name: "oldest_pending_seconds",
			Help: "Age of the oldest object event waiting for a replication target.",
		}, replicationLabels)
		replicationPendingDeletes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: "hangar", Subsystem: "replication", Name: "pending_deletes",
			Help: "Permanent version deletions not yet acknowledged by a replication target.",
		}, replicationLabels)
		replicationCompleted = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "replication", Name: "completed_total",
			Help: "Versions and deletes replicated to a target.",
		}, replicationLabels)
		replicationFailed = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "replication", Name: "failed_total",
			Help: "Failed replication attempts to a target.",
		}, replicationLabels)
		replicationSkippedSSEC = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "replication", Name: "skipped_ssec_total",
			Help: "SSE-C versions that could not be replicated to a target.",
		}, replicationLabels)
		replicationBytesSent = prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "hangar", Subsystem: "replication", Name: "bytes_sent_total",
			Help: "Object bytes sent to a replication target.",
		}, replicationLabels)
		replicationSeen = map[replicationSeries]replicationTotals{}

		registry.MustRegister(
			requestsTotal,
			requestDuration,
			inflightGauge,
			gcLastTick, gcDeleted, gcFreedBytes, gcOrphan, gcTotalChunks,
			scrubLastTick, scrubCorrupted, scrubQuarantined,
			scrubMissingFiles, scrubDanglingRefs, scrubBytesScanned,
			diskFreeBytes, diskTotalBytes, nodeUsedBytes, nodeMaxBytesGauge,
			multipartInflight,
			driveOnline, driveFreeBytes, driveTotalBytes, ecDegradedChunks,
			metadataCopyOnline, metadataCopyLag,
			notifyBacklog, notifyOldestPending,
			replicationBacklog, replicationOldestPending, replicationPendingDeletes, replicationCompleted, replicationFailed, replicationSkippedSSEC, replicationBytesSent,
			clusterViewVersion, clusterLayoutVersion, clusterAlivePeers, clusterTotalPeers,
			clusterGCLeader, clusterECDataShards, clusterECParityShards,
			collectors.NewGoCollector(),
			collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		)
	})
}

func Registry() *prometheus.Registry {
	Init()
	return registry
}

func Middleware(api string) fiber.Handler {
	Init()

	return func(c *fiber.Ctx) error {
		inflightGauge.WithLabelValues(api).Inc()
		start := time.Now()

		err := c.Next()

		code := c.Response().StatusCode()
		if err != nil {
			if fe, ok := err.(*fiber.Error); ok {
				code = fe.Code
			} else if code < 400 {
				code = fiber.StatusInternalServerError
			}
		}

		status := strconv.Itoa(code)
		method := c.Method()
		dur := time.Since(start).Seconds()

		requestsTotal.WithLabelValues(api, method, status).Inc()
		requestDuration.WithLabelValues(api, method, status).Observe(dur)
		inflightGauge.WithLabelValues(api).Dec()

		return err
	}
}

func Handler() fiber.Handler {
	Init()
	return adaptor.HTTPHandler(promhttp.HandlerFor(registry, promhttp.HandlerOpts{Registry: registry}))
}

func ObserveGC(total, orphan, deleted int, freedBytesDelta int64, tick time.Time) {
	Init()
	gcTotalChunks.Set(float64(total))
	gcOrphan.Set(float64(orphan))
	if deleted > 0 {
		gcDeleted.Add(float64(deleted))
	}
	if freedBytesDelta > 0 {
		gcFreedBytes.Add(float64(freedBytesDelta))
	}
	if !tick.IsZero() {
		gcLastTick.Set(float64(tick.Unix()))
	}
}

func ObserveScrub(corruptedDelta, quarantinedDelta int, bytesScannedDelta int64, missing, dangling int, tick time.Time) {
	Init()
	if corruptedDelta > 0 {
		scrubCorrupted.Add(float64(corruptedDelta))
	}
	if quarantinedDelta > 0 {
		scrubQuarantined.Add(float64(quarantinedDelta))
	}
	if bytesScannedDelta > 0 {
		scrubBytesScanned.Add(float64(bytesScannedDelta))
	}
	scrubMissingFiles.Set(float64(missing))
	scrubDanglingRefs.Set(float64(dangling))
	if !tick.IsZero() {
		scrubLastTick.Set(float64(tick.Unix()))
	}
}

func ObserveDisk(free, total, nodeUsed, nodeMax int64) {
	Init()
	if free >= 0 {
		diskFreeBytes.Set(float64(free))
	}
	if total >= 0 {
		diskTotalBytes.Set(float64(total))
	}
	if nodeUsed >= 0 {
		nodeUsedBytes.Set(float64(nodeUsed))
	}
	nodeMaxBytesGauge.Set(float64(nodeMax))
}

type DriveSample struct {
	Index      int
	Online     bool
	FreeBytes  int64
	TotalBytes int64
}

func ObserveDrives(drives []DriveSample, degraded int64) {
	Init()
	for _, d := range drives {
		label := strconv.Itoa(d.Index)

		online := 0.0
		if d.Online {
			online = 1
		}
		driveOnline.WithLabelValues(label).Set(online)

		if d.FreeBytes >= 0 {
			driveFreeBytes.WithLabelValues(label).Set(float64(d.FreeBytes))
		}
		if d.TotalBytes >= 0 {
			driveTotalBytes.WithLabelValues(label).Set(float64(d.TotalBytes))
		}
	}
	ecDegradedChunks.Set(float64(degraded))
}

type MetadataCopySample struct {
	Drive  int
	Online bool
	Lag    uint64
}

func ObserveMetadataCopies(copies []MetadataCopySample) {
	Init()
	for _, c := range copies {
		label := strconv.Itoa(c.Drive)

		online := 0.0
		if c.Online {
			online = 1
		}
		metadataCopyOnline.WithLabelValues(label).Set(online)
		metadataCopyLag.WithLabelValues(label).Set(float64(c.Lag))
	}
}

func MultipartInflightInc() {
	Init()
	multipartInflight.Inc()
}

func MultipartInflightDec() {
	Init()
	multipartInflight.Dec()
}

func ObserveNotify(target string, backlog uint64, oldestPendingSeconds float64) {
	Init()
	notifyBacklog.WithLabelValues(target).Set(float64(backlog))
	notifyOldestPending.WithLabelValues(target).Set(oldestPendingSeconds)
}

type ReplicationSample struct {
	Bucket               string
	Target               string
	Backlog              uint64
	OldestPendingSeconds float64
	PendingDeletes       uint64
	Completed            uint64
	Failed               uint64
	SkippedSSEC          uint64
	BytesSent            uint64
}

type replicationSeries struct {
	bucket string
	target string
}

type replicationTotals struct {
	completed   uint64
	failed      uint64
	skippedSSEC uint64
	bytesSent   uint64
}

func ObserveReplication(s ReplicationSample) {
	Init()
	replicationBacklog.WithLabelValues(s.Bucket, s.Target).Set(float64(s.Backlog))
	replicationOldestPending.WithLabelValues(s.Bucket, s.Target).Set(s.OldestPendingSeconds)
	replicationPendingDeletes.WithLabelValues(s.Bucket, s.Target).Set(float64(s.PendingDeletes))

	replicationMu.Lock()
	defer replicationMu.Unlock()

	series := replicationSeries{bucket: s.Bucket, target: s.Target}
	seen := replicationSeen[series]
	addSince(replicationCompleted.WithLabelValues(s.Bucket, s.Target), seen.completed, s.Completed)
	addSince(replicationFailed.WithLabelValues(s.Bucket, s.Target), seen.failed, s.Failed)
	addSince(replicationSkippedSSEC.WithLabelValues(s.Bucket, s.Target), seen.skippedSSEC, s.SkippedSSEC)
	addSince(replicationBytesSent.WithLabelValues(s.Bucket, s.Target), seen.bytesSent, s.BytesSent)
	replicationSeen[series] = replicationTotals{completed: s.Completed, failed: s.Failed, skippedSSEC: s.SkippedSSEC, bytesSent: s.BytesSent}
}

// addSince turns a sampled running total into counter increments; a total below the previous
// sample means its source restarted from zero.
func addSince(c prometheus.Counter, previous, current uint64) {
	if current < previous {
		previous = 0
	}
	c.Add(float64(current - previous))
}

func ForgetReplication(bucket, target string) {
	Init()
	for _, g := range []*prometheus.GaugeVec{replicationBacklog, replicationOldestPending, replicationPendingDeletes} {
		g.DeleteLabelValues(bucket, target)
	}
	for _, c := range []*prometheus.CounterVec{replicationCompleted, replicationFailed, replicationSkippedSSEC, replicationBytesSent} {
		c.DeleteLabelValues(bucket, target)
	}

	replicationMu.Lock()
	defer replicationMu.Unlock()
	delete(replicationSeen, replicationSeries{bucket: bucket, target: target})
}

func ObserveCluster(viewVersion, layoutVersion uint64, alivePeers, totalPeers int, gcLeader bool, ecData, ecParity int) {
	Init()
	clusterViewVersion.Set(float64(viewVersion))
	clusterLayoutVersion.Set(float64(layoutVersion))
	clusterAlivePeers.Set(float64(alivePeers))
	clusterTotalPeers.Set(float64(totalPeers))
	if gcLeader {
		clusterGCLeader.Set(1)
	} else {
		clusterGCLeader.Set(0)
	}
	clusterECDataShards.Set(float64(ecData))
	clusterECParityShards.Set(float64(ecParity))
}

func ResetForTest() {
	initOnce = sync.Once{}
	registry = nil
}
