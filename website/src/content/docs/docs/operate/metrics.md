---
title: Metrics
description: Expose Prometheus metrics on a separate listener, the series Hangar publishes, and what to alert on.
---

This page shows you how to expose Prometheus metrics, lists every series Hangar publishes, and suggests alerts.

## Enable

```toml
[metrics]
enabled   = true
bind_addr = "127.0.0.1:9100"
```

| Key | Default | Meaning |
|---|---|---|
| `enabled` | `false` | Start the metrics listener. |
| `bind_addr` | `127.0.0.1:9100` | Address of the metrics listener, separate from the S3 and admin API ports. |

Scrape `http://<host>:9100/metrics`. The same listener answers `GET /healthz` with `ok`. The output includes the standard `go_*` and `process_*` series plus the `hangar_*` series below.

The default address only accepts local connections. To scrape from another host, or from outside a container, set `bind_addr = ":9100"` and restrict the port with a firewall or a private network: the endpoint has no authentication.

## Series

### Requests

| Name | Type | Labels | Meaning |
|---|---|---|---|
| `hangar_requests_total` | counter | `api`, `method`, `status` | Requests handled. `api` is `http` or `s3`, `status` the HTTP status code. |
| `hangar_request_duration_seconds` | histogram | `api`, `method`, `status` | Request latency. Buckets from 1 ms to 30 s. |
| `hangar_requests_inflight` | gauge | `api` | Requests in progress. |
| `hangar_multipart_inflight` | gauge | none | Multipart uploads started by this process and not yet completed or aborted. Starts at `0` on every restart. |

### Garbage collection

Updated after each garbage collection run, every `[gc] interval` (default `"24h"`).

| Name | Type | Meaning |
|---|---|---|
| `hangar_gc_last_tick_seconds` | gauge | Unix time of the last run. `0` if none yet. |
| `hangar_gc_deleted_chunks_total` | counter | Chunks deleted. |
| `hangar_gc_freed_bytes_total` | counter | Bytes freed. |
| `hangar_gc_orphan_chunks` | gauge | Unreferenced chunks found by the last run. |
| `hangar_gc_total_chunks` | gauge | Chunks seen by the last run. |

### Scrub

Updated after each scheduled [scrub](/docs/operate/scrub/).

| Name | Type | Meaning |
|---|---|---|
| `hangar_scrub_last_tick_seconds` | gauge | Unix time of the last run. `0` if none yet. |
| `hangar_scrub_corrupted_total` | counter | Corrupt chunks found. |
| `hangar_scrub_quarantined_total` | counter | Chunks moved to quarantine. |
| `hangar_scrub_bytes_scanned_total` | counter | Bytes read. |
| `hangar_scrub_missing_files` | gauge | Referenced chunks missing from disk at the last run. |
| `hangar_scrub_dangling_refs` | gauge | Malformed references at the last run. |

### Disk

Sampled every 30 seconds. See [Disk safeguards](/docs/operate/disk-safeguards/).

| Name | Type | Meaning |
|---|---|---|
| `hangar_disk_free_bytes` | gauge | Free bytes on the data filesystem. |
| `hangar_disk_total_bytes` | gauge | Size of the data filesystem. |
| `hangar_disk_node_used_bytes` | gauge | Size of `data_directory`, when `node_max_bytes` is set. |
| `hangar_disk_node_max_bytes` | gauge | Configured `node_max_bytes`. `0` means no cap. |

### Drives

Sampled every 30 seconds on a node with a [drive set](/docs/operate/drives/). `drive` is the drive index shown by `hangar storage status`.

| Name | Type | Meaning |
|---|---|---|
| `hangar_drive_online{drive}` | gauge | `1` when the drive is online, `0` when it is offline or being refilled. |
| `hangar_drive_free_bytes{drive}` | gauge | Free bytes on the drive's filesystem. |
| `hangar_drive_total_bytes{drive}` | gauge | Size of the drive's filesystem. |
| `hangar_ec_degraded_chunks` | gauge | Chunks stored with shards missing, waiting for the healer. |
| `hangar_metadata_copy_online{drive}` | gauge | `1` when the [metadata copy](/docs/operate/drives/#metadata-protection) on the drive takes every write, `0` while it is missing, stale or being rebuilt. |
| `hangar_metadata_copy_lag{drive}` | gauge | Metadata batches the copy on the drive is behind the others; `0` for a copy that takes every write. |

### Notifications

Published when at least one `[[notify.webhook]]` is configured, sampled every 15 seconds. See [Event notifications](/docs/s3/event-notifications/).

| Name | Type | Labels | Meaning |
|---|---|---|---|
| `hangar_notify_backlog` | gauge | `target` | Events the target has not processed yet. |
| `hangar_notify_oldest_pending_seconds` | gauge | `target` | Age of the oldest event waiting for the target. `0` when nothing waits. |

### Replication

Published once a bucket replicates to a target, sampled every 15 seconds. `target` is the target ARN. See [Bucket replication](/docs/s3/replication/).

| Name | Type | Labels | Meaning |
|---|---|---|---|
| `hangar_replication_backlog` | gauge | `bucket`, `target` | Changes the target has not processed yet. |
| `hangar_replication_oldest_pending_seconds` | gauge | `bucket`, `target` | Age of the oldest change waiting for the target. `0` when nothing waits. |
| `hangar_replication_pending_deletes` | gauge | `bucket`, `target` | Permanent version deletions the target has not acknowledged yet. |
| `hangar_replication_completed_total` | counter | `bucket`, `target` | Versions and deletes the target acknowledged. |
| `hangar_replication_failed_total` | counter | `bucket`, `target` | Failed send attempts. |
| `hangar_replication_skipped_ssec_total` | counter | `bucket`, `target` | SSE-C versions that could not be sent. |
| `hangar_replication_bytes_sent_total` | counter | `bucket`, `target` | Object bytes sent to the target. |

The series of a target disappear when no enabled rule sends to it anymore.

### Cluster

Published in [cluster mode](/docs/cluster/overview/), sampled every 5 seconds. They stay at `0` on a single node.

| Name | Type | Meaning |
|---|---|---|
| `hangar_cluster_view_version` | gauge | Version of this node's membership view. Rises on every membership change. |
| `hangar_cluster_layout_version` | gauge | Version of the layout this node applies. |
| `hangar_cluster_alive_peers` | gauge | Nodes this node sees as `active`, itself included. |
| `hangar_cluster_total_peers` | gauge | Nodes this node knows, itself included. |
| `hangar_cluster_gc_leader` | gauge | `1` if this node runs the cluster-wide scheduled jobs, `0` otherwise. |
| `hangar_cluster_ec_data_shards` | gauge | Erasure coding `k` the cluster stores new chunks with, `0` for replication. |
| `hangar_cluster_ec_parity_shards` | gauge | Erasure coding `m` the cluster stores new chunks with. |

## What to alert on

- `increase(hangar_scrub_corrupted_total[1d]) > 0`: bit rot or a failing disk.
- `hangar_scrub_missing_files > 0`: objects whose data is gone.
- `min(hangar_drive_online) == 0`: a drive of the drive set is offline or being refilled. `hangar storage status` shows its last error.
- `hangar_ec_degraded_chunks > 0` for more than an hour: shards wait for a drive that does not come back. Replace it.
- `min(hangar_metadata_copy_online) == 0` for more than a few minutes: a metadata copy is out of the mirror and the node runs with one copy less. `hangar storage status` shows why under `metadata`.
- `hangar_disk_free_bytes` projected to fall under your `min_free_bytes` within the hour, for example with `predict_linear(hangar_disk_free_bytes[6h], 3600) < 5368709120`.
- `rate(hangar_requests_total{status=~"5.."}[5m]) > 0` sustained.
- `histogram_quantile(0.99, sum(rate(hangar_request_duration_seconds_bucket[5m])) by (le, api))` above your latency objective.
- `time() - hangar_gc_last_tick_seconds > 2 * 24 * 3600` with the default GC interval: garbage collection has stopped. In cluster mode, read it on the node where `hangar_cluster_gc_leader` is `1`.
- `hangar_notify_oldest_pending_seconds > 300`: a webhook target is failing or too slow. `GET /admin/notify/status` shows its last error.
- `hangar_replication_oldest_pending_seconds > 300`: a replication target is unreachable or too slow. `hangar replication status` shows its last error.
- `increase(hangar_replication_failed_total[15m]) > 0` with no `increase(hangar_replication_completed_total[15m])`: every send to a target fails.
- In cluster mode, `hangar_cluster_alive_peers < hangar_cluster_total_peers`: a node is down. Also check that `sum(hangar_cluster_gc_leader)` across nodes is `1`.

## Limits

- The metrics endpoint has no authentication. Keep it on a private interface.
- Each node publishes its own series. In cluster mode, scrape every node.
- In cluster mode, only the node that runs garbage collection updates the `hangar_gc_*` series, with the chunks of every node.
- The latency histogram keeps one set of buckets per `api`, `method` and `status` combination. The number of combinations is bounded by the HTTP methods and status codes Hangar returns.

## Next

Run Hangar on several nodes: [Cluster overview](/docs/cluster/overview/).
