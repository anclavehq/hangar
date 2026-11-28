---
title: Architecture
description: Layers, write/read paths, multipart encoding, GC, scrub, lifecycle, audit.
---

Hangar is a single-binary daemon. All persistent state lives under `data_directory`.

## Layers

```
┌──────────────────────────────────────────────────────────────┐
│ CLI ( cmd/ )                                                 │
│   hangar server | bucket | s3keys | backup | scrub           │
└──────────────────────┬───────────────────────────────────────┘
                       │
┌──────────────────────▼───────────────────────────────────────┐
│ API layer                                                    │
│   internal/api/http     — native admin + object API          │
│   internal/api/s3       — SigV4-authenticated S3 API         │
│   internal/api/metrics  — Prometheus (opt-in)                │
└──────────────────────┬───────────────────────────────────────┘
                       │
┌──────────────────────▼───────────────────────────────────────┐
│ Service layer                                                │
│   bucket | object | auth | gc | scrub | lifecycle |          │
│   sse(keyring) | audit | backup | metrics | diskspace        │
└──────────────────────┬───────────────────────────────────────┘
                       │
┌──────────┬───────────┴────────────┬───────────────────────────┐
│ Chunker  │ Pebble KV              │  Crypto (AEAD + HKDF)     │
│ crc32c   │ buckets, objects,      │  pkg/crypto/aead.go       │
│ zstd     │ inline payloads, mpu,  │                           │
│          │ tokens, ssekr, cors... │                           │
└────┬─────┴────────────────────────┴───────────────────────────┘
     │
┌────▼─────────────────────────────────────────────────────────┐
│ Filesystem chunks (content-addressed)                        │
│   data/chunks/<aa>/<bb>/<checksum-hex>.v3                    │
│   data/chunks/.corrupted/  (quarantine, populated by scrub)  │
└──────────────────────────────────────────────────────────────┘
```

The S3 router and the native HTTP router are separate Fiber apps, listening on separate ports, sharing the service layer.

## Write path (`PUT object`)

1. Probe content-type from first 4 KiB if not provided.
2. Enforce disk safeguards (`min_free_bytes`, `min_free_pct`, `node_max_bytes`) and quota. A built-in reserve of 5% of the data filesystem, capped at 1 GiB, always stays free for Pebble even when no safeguard is configured: a flush that hits a full disk retries forever and blocks every metadata write, deletes included, so writes are refused (507) before the disk fills. Pebble write stalls are logged at warn level when they start and end (with their duration), and failed background flushes or compactions at error level, at most once every 10 seconds with the count of repeats. Pebble stops writes only when L0 reaches 32 sublevels instead of its default of 12: on two vCPUs a sustained mix of reads and small writes used to hit the default limit while the single compaction drained L0, which paused every write for up to several seconds.
3. If SSE requested, derive per-object key (HKDF for SSE-S3, copy raw key for SSE-C). For SSE-S3, the active keyring entry's ID is recorded in metadata.
4. Read up to 128 KiB + 1 byte. An object of at most 128 KiB is stored inline (step 5a); a larger one goes through the chunker (step 5b). The body is hashed once with blake3 for `object_hash`.
5. a. **Inline**: the body is encoded like a chunk (header, optional zstd, optional AEAD seal) and written to Pebble under `inline:<id>`, in the same batch as the metadata. No chunk file, no file or directory fsync: the Pebble commit (synced when `sync_writes` is on) is the only durable write. Each write gets a fresh random id, so versions and copies own their payload. Inline objects are never used in cluster mode, and multipart parts are never inline.
   b. **Chunked**: split into `chunk_size` pieces. For each chunk: zstd-compress (kept only when it saves at least 1/8) → AEAD-seal (if SSE) → CRC32C + CRC32 checksum → write `data/chunks/aa/bb/<checksum>.v3` to a temp file if absent. When a file with that id already exists, it is read back and compared byte for byte (decoded plaintext, or the sealed bytes): equal content is deduplicated, different content is stored under the next free id `<checksum>-<n>.v3` (n up to 32) and nothing is ever overwritten. Chunk buffers come from a process-wide pool sized from the memory limit (see [Memory limit](/configuration/#memory-limit)): each request waits for its first buffer (bounded by the request context and 15 seconds, after which the request fails with 503 SlowDown), and reading and encoding chunk N+1 overlaps writing chunk N only when a second buffer is free (at most two per request). On Linux the buffers are anonymous mappings outside the Go heap, so they do not inflate the garbage collector's heap target. When `sync_writes` is on, temp files are fsynced in parallel, renamed into place, then their directories are fsynced, all before the metadata commit; with `sync_writes` off, neither the files nor the directories are fsynced.
6. Compute the MD5 of the body → ETag (reused from `Content-MD5` verification when the client sent one).
7. Write `Metadatas{ETag, Size, ChunkHashes or InlineID, SSE…, Checksum…}` to Pebble under `metadata:<bucket>/<key>`.
8. Release the in-flight pins on the new chunks. Until then GC will not remove them.

### Chunk format

A chunk file starts with a 5-byte header, `HGC` + a version byte + flags (bit 0 zstd, bit 1 sealed), so reads never depend on the current `enable_compression` value. The id names the format and the digest:

| Id | Header | Digest |
|----|--------|--------|
| `<checksum-hex>.v3` or `<checksum-hex>-<n>.v3` (written today) | `HGC\x03` | CRC32C, CRC32 (IEEE) and length of the plaintext, or of the whole file when sealed, 16 bytes in hex |
| `<sha256-hex>.v2` | `HGC\x02` | SHA-256 of the plaintext, or of the whole file when sealed |
| `<blake3-hex>.v1` | `HGC\x01` | blake3 of the plaintext, or of the whole file when sealed |
| `<blake3-hex>` (legacy) | none | blake3 of the plaintext, or of the sealed file |

All four stay readable and are verified by scrub, which recomputes the digest. The `.v3` checksum is not collision resistant: it only addresses the chunk, and the byte-for-byte comparison on write is what makes dedup safe. Dedup only matches chunks of the same format. EC shards append `_s<n>` to any of these ids, after the `-<n>` collision suffix.

## Read path (`GET object`)

1. Load metadata.
2. If SSE-C, validate customer headers against stored MD5.
3. If SSE-S3, look up `SSEKeyID` in the keyring (defaults to `default`) and derive per-object key from master + stored salt.
4. Inline objects are read from `inline:<id>` in one lookup. Chunked objects stream chunk-by-chunk: open file → read header → AEAD-open (if sealed) → zstd-decode (if flagged) → emit. Chunks written before v1 (no `.v1` suffix) are still read: plain ones are told apart by their blake3, sealed ones by their expected plaintext length.
5. `Range` requests skip leading bytes inside the first chunk and `LimitReader` the tail.

## Multipart

- **Initiate** writes a `MultipartHeader` and assigns a 16-byte hex `UploadID`. SSE config (including `SSEKeyID`) is captured here so every part inherits.
- **UploadPart** chunks the part body and encrypts it with a per-attempt key (HKDF of the upload key and a random 16-byte salt stored with the part) and nonces `(partNoncePrefix, partNumber<<40 | localIdx)`, so neither different parts nor re-uploads of the same part reuse a (key, nonce) pair.
- **Complete** concatenates part chunk lists into a single `Metadatas`. For SSE objects, parallel `SSEPartNumbers` + `SSEPartChunkCounts` arrays let the reader recover `(partNumber, localIdx)` from a global chunk index; `SSEPartKeySalts` lets it re-derive each part's key.

## Garbage collection

Garbage collection is mark-and-sweep, with no reference counts. Each run walks `metadata:`, `version:` and `mpupart:` entries to build the set of live chunk hashes, then walks `data/chunks/` and deletes chunk files that are not in the set. Chunks younger than one hour are skipped, and chunks held by an in-flight write are not removed. Stale dot-files (temporary files) older than one hour are removed too. Inline payloads are swept the same way: payloads under `inline:` that no `metadata:` or `version:` record references in the same Pebble snapshot are deleted. Overwriting or deleting an inline object leaves its payload in Pebble until the next run. In cluster mode the sweep is disabled and the run is a no-op.

## Integrity scrub

`hangar scrub run` (or the scheduled scrub if `[scrub] interval_hours > 0`):

- Walks `data/chunks/`, re-hashes each chunk, compares with the filename.
- Moves mismatched files to `data/chunks/.corrupted/` (unless `--dry-run`).
- Cross-checks the chunk hashes referenced by object metadata against the files on disk.
- Reports `{Corrupted, Quarantined, MissingFiles, DanglingRefs, BytesScanned}`. Counters are exposed via Prometheus (`hangar_scrub_*`).

## Lifecycle

Per-bucket XML rules persisted under `lifecycle:<bucket>`. A scheduler runs every `[lifecycle] interval_hours` and:

- Deletes objects older than `Expiration.Days` whose `Key` matches the rule's `Prefix` (longest-prefix-wins).
- Aborts multipart uploads older than `AbortIncompleteMultipartUpload.DaysAfterInitiation`.

The admin endpoint `POST /admin/lifecycle/run` triggers an immediate scan.

## CORS

Per-bucket XML config persisted under `cors:<bucket>`. The S3 router has a global preflight handler (`OPTIONS`) and a response middleware that adds `Access-Control-*` headers to cross-origin actual requests. Origin patterns support `*` and glob (`*.example.com`).

## Audit log

When `[audit] enabled = true`, every admin action and significant system event appends a JSONL record to `audit.log`. Rotated by size (`max_size_mb`) and pruned by count (`max_backups`) and age (`retention_days`). Reads via `/admin/audit?limit=N`.

## SSE keyring

Pebble keys `ssekr:keys:<id>` (raw 32-byte key + creation time) and `ssekr:active` (current active key id). Bootstrap on startup seeds `default` from `[security] master_key_b64` if absent. Rotation creates a new random key and switches `ssekr:active`. Existing objects record the key id they were sealed under (`Metadatas.SSEKeyID`), so old keys must remain in the ring for their objects to remain readable.

## Authentication

- **HTTP API** — per-bucket tokens stored as SHA-256(secret). Tokens created by older versions stay argon2id-hashed, keep working, and are re-hashed to SHA-256 on first use. `Authorization: Bearer <id>.<secret>`.
- **S3 API** — SigV4 over an `S3Key` (access key + raw secret). Permissions: `read`, `write`, `delete`, `admin`. Keys can be restricted to a list of buckets.
- **Admin** — `/admin/*` is unauthenticated by design; place behind a reverse proxy.

## What lives where in Pebble

| Kind                       | Key prefix          |
|----------------------------|---------------------|
| Bucket info                | `bucket:`           |
| Object metadata            | `metadata:`         |
| Object version metadata    | `version:`          |
| Inline object payload      | `inline:`           |
| Multipart header           | `mpu:`              |
| Multipart part             | `mpupart:`          |
| Bucket token               | `auth:bucket:…`     |
| S3 access key              | `auth:s3keys:…`     |
| SSE keyring entry          | `ssekr:keys:…`      |
| SSE active key pointer     | `ssekr:active`      |
| Per-bucket CORS config     | `cors:<bucket>`     |
| Per-bucket lifecycle config| `lifecycle:<bucket>`|
| Per-bucket usage counters  | `usage:<bucket>/…`  |

Records under `metadata:`, `version:`, `mpu:` and `mpupart:` use a compact binary encoding: a leading `0x01` version byte followed by protobuf wire-format fields (field numbers shared across the four record kinds, unknown fields skipped, so new fields can be added without a format bump). SHA-256 chunk hashes are stored as packed 32-byte digests. Records written by older releases are JSON (first byte `{`); readers accept both forever and nothing is rewritten in bulk. Listing, quota, the GC live-set scan and the inline-reference scan decode only the fields they need.

Quota checks read per-bucket usage counters instead of scanning the bucket. A bucket's usage is the number of current object records under `metadata:<bucket>/` and the sum of their sizes: noncurrent versions are not counted, and a delete marker that is the current version counts as one object of 0 bytes. The counters are split into 256 shards per bucket and every write of a current record (put, overwrite, copy, multipart completion, delete, delete marker, version removal or promotion, lifecycle expiry, forced bucket deletion) updates its shard in the same Pebble batch, so a crash cannot leave them out of step with the records. On the first start of a single-node server after an upgrade, a one-time backfill scans the existing records and writes the counters together with a completion marker in one batch; until the marker exists, quota falls back to the scan. Cluster mode keeps scanning the local records and clears the marker at startup, so returning to single-node rebuilds the counters.

Chunks of objects larger than 128 KiB are on the filesystem at `data/chunks/<aa>/<bb>/<id>`. Quarantined chunks live under `data/chunks/.corrupted/`. The audit log is `data/audit.log` by default (configurable).
