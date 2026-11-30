---
title: Lifecycle
description: Expire objects, old versions and leftover delete markers, and abort stale multipart uploads, with standard S3 lifecycle rules.
---

Lifecycle rules delete objects once they reach a given age or date, clean up old versions and leftover delete markers, and abort multipart uploads that were never completed. A rule can target a key prefix, object tags and a size range. You write the rules with any S3 client, and Hangar applies them on a schedule or when you trigger a run.

## Configure rules

Write the rules to a file:

```json
{
  "Rules": [
    {
      "ID": "expire-tmp",
      "Status": "Enabled",
      "Filter": { "Prefix": "tmp/" },
      "Expiration": { "Days": 7 },
      "AbortIncompleteMultipartUpload": { "DaysAfterInitiation": 1 }
    }
  ]
}
```

Then apply them:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-bucket-lifecycle-configuration \
  --bucket photos --lifecycle-configuration file://lifecycle.json

aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-bucket-lifecycle-configuration --bucket photos

aws --endpoint-url http://127.0.0.1:9000 \
  s3api delete-bucket-lifecycle --bucket photos
```

These map to `PUT`, `GET` and `DELETE` on `/:bucket?lifecycle`. The equivalent XML body:

```xml
<LifecycleConfiguration>
  <Rule>
    <ID>expire-tmp</ID>
    <Status>Enabled</Status>
    <Filter><Prefix>tmp/</Prefix></Filter>
    <Expiration><Days>7</Days></Expiration>
    <AbortIncompleteMultipartUpload>
      <DaysAfterInitiation>1</DaysAfterInitiation>
    </AbortIncompleteMultipartUpload>
  </Rule>
</LifecycleConfiguration>
```

A `PUT` replaces the whole configuration. `GET` on a bucket without rules returns `404 NoSuchLifecycleConfiguration`.

The `hangar` CLI talks to the admin API and uses its own JSON shape:

```bash
cat > rules.json <<'EOF'
{"rules":[
  {"id":"logs","enabled":true,"prefix":"logs/","expiration_days":30,"abort_multipart_after_days":2},
  {"id":"tmp-tag","enabled":true,"tags":[{"key":"class","value":"tmp"}],"object_size_greater_than":1048576,"expiration_days":1},
  {"id":"old-versions","enabled":true,"noncurrent_days":30,"newer_noncurrent_versions":3},
  {"id":"markers","enabled":true,"expired_object_delete_marker":true}
]}
EOF

hangar bucket lifecycle set photos -f rules.json
hangar bucket lifecycle get photos
hangar bucket lifecycle delete photos
```

Each JSON rule takes `id`, `enabled`, and any of these fields:

| Field | S3 element |
|---|---|
| `prefix` | `Filter.Prefix`, or the top-level `Prefix` |
| `tags`, a list of `{"key": ..., "value": ...}` | `Filter.Tag`, or every `Tag` inside `Filter.And` |
| `object_size_greater_than`, `object_size_less_than` | `Filter.ObjectSizeGreaterThan`, `Filter.ObjectSizeLessThan` |
| `expiration_days` | `Expiration.Days` |
| `expiration_date`, RFC 3339 at midnight UTC | `Expiration.Date` |
| `expired_object_delete_marker` | `Expiration.ExpiredObjectDeleteMarker` |
| `noncurrent_days`, `newer_noncurrent_versions` | `NoncurrentVersionExpiration` |
| `abort_multipart_after_days` | `AbortIncompleteMultipartUpload.DaysAfterInitiation` |

The admin API checks rules the same way as the S3 API and returns `400` with the reason.

## Supported elements

| Element | Status |
|---|---|
| `Rule.ID`, up to 255 characters and unique | Supported |
| `Rule.Status` (`Enabled` / `Disabled`) | Supported |
| `Rule.Prefix` | Supported |
| `Filter.Prefix`, `Filter.Tag`, `Filter.ObjectSizeGreaterThan`, `Filter.ObjectSizeLessThan` | Supported |
| `Filter.And` with a `Prefix`, several `Tag` and both size bounds | Supported |
| `Expiration.Days`, `Expiration.Date` | Supported |
| `Expiration.ExpiredObjectDeleteMarker` | Supported |
| `NoncurrentVersionExpiration.NoncurrentDays`, `NoncurrentVersionExpiration.NewerNoncurrentVersions` | Supported |
| `AbortIncompleteMultipartUpload.DaysAfterInitiation` | Supported |
| `Transition`, `NoncurrentVersionTransition` | Not supported |

Hangar has a single storage class, so a rule with `Transition` or `NoncurrentVersionTransition` is rejected with `400 InvalidStorageClass`, the same answer MinIO gives when a transition names a tier it does not know.

A `PUT` is checked the way AWS S3 checks it:

- `400 MalformedXML`: no rule, a `Status` other than `Enabled` or `Disabled`, a rule without any action, both `Prefix` and `Filter` on one rule, a `Filter` with more than one condition outside `And`, an empty `Expiration`, or `Days` together with `Date`.
- `400 InvalidArgument`: a `Days`, `NoncurrentDays` or `DaysAfterInitiation` that is not a positive integer, a `NewerNoncurrentVersions` outside 1 to 100, a `Date` that is not at midnight UTC, `ExpiredObjectDeleteMarker` together with `Days` or `Date`, an empty or too long tag key, the same tag key twice, an `ObjectSizeGreaterThan` that is not below `ObjectSizeLessThan`, a duplicate or too long rule `ID`, or a tag or size filter on a rule with `AbortIncompleteMultipartUpload` or `ExpiredObjectDeleteMarker`.

## How rules apply

An object matches a rule when its key starts with the rule prefix, it carries every tag of the rule with the same value, and its size is strictly between the size bounds that are set. A rule without a filter matches every object. When several enabled rules match, each of them applies, so the shortest delay wins.

- **Expiration.** The current version expires once its age since last write reaches `Days`, or once `Date` has passed, whatever its age. In an unversioned bucket the object is deleted. In a versioned bucket expiration works like a `DELETE` without `versionId`: it adds a delete marker and keeps the older versions.
- **Expired delete markers.** A delete marker that is the only version left of a key is removed when a matching rule sets `ExpiredObjectDeleteMarker`, or when a matching rule has `Expiration.Days` and the marker is at least that old. A marker that still hides older versions is kept.
- **Noncurrent versions.** In a versioned bucket, a version becomes noncurrent when a newer version or a delete marker replaces it. It is deleted once it has been noncurrent for `NoncurrentDays`. With `NewerNoncurrentVersions`, that many of the newest noncurrent versions are kept whatever their age. Tag and size filters are checked against each version.
- **Stale multipart uploads.** An upload is aborted when a rule with `DaysAfterInitiation` matches its key prefix and the upload was started at least that many days ago.
- **Object Lock.** Versions under [Object Lock](/docs/s3/object-lock/) are never removed: a locked noncurrent version is skipped, and so is an expired locked object in an unversioned bucket.

Disk space held by expired objects and aborted uploads is reclaimed afterwards by garbage collection.

## When rules run

The scheduler is on by default and runs once a day, except on a data directory created by a release before the default changed: there it stays off unless you set `enabled = true`, and the server logs a warning saying so. A pass over buckets without rules costs one metadata read per bucket. Change the interval, or turn the scheduler off, in the server configuration:

```toml
[lifecycle]
enabled  = true
interval = "24h"
```

`interval` defaults to `"24h"` and must be at least `"1m"`. The first run happens one interval after the server starts.

To run a pass now, whether the scheduler is on or not:

```bash
hangar lifecycle run start

curl -X POST "http://127.0.0.1:8080/admin/lifecycle/run" \
  -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN"
```

The pass runs in the background: the request answers `202` at once, and `409` while a pass started this way or a scheduled pass is still running. A scheduled pass that comes while a manual run is in progress is skipped until the next interval. Follow it with `hangar lifecycle run status -o json` or `GET /admin/lifecycle/run`:

```json
{
  "state": "succeeded",
  "started_at": "2026-11-30T09:00:00Z",
  "finished_at": "2026-11-30T09:00:04Z",
  "stats": {
    "buckets_scanned": 3,
    "objects_expired": 142,
    "delete_markers_removed": 4,
    "noncurrent_versions_expired": 37,
    "multiparts_aborted": 2
  }
}
```

`state` is `idle` before the first manual pass, then `running`, `succeeded` or `failed`, with `last_error` on failure. A pass stops when the server shuts down.

## Limits

- In cluster mode, the scheduled pass runs on one node only, the active node with the lowest id.

Next: encrypt objects at rest with [Encryption](/docs/s3/encryption/).
