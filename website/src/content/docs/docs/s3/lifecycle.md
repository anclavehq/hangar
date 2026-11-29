---
title: Lifecycle
description: Expire objects after a number of days and abort stale multipart uploads, with standard S3 lifecycle rules.
---

Lifecycle rules delete objects once they reach a given age and clean up multipart uploads that were never completed. You write the rules with any S3 client, and Hangar applies them on a schedule or when you trigger a run.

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

A `PUT` replaces the whole configuration. It returns `400 MalformedXML` when there is no rule, when a `Status` is not `Enabled` or `Disabled`, or when a rule has neither `Expiration` nor `AbortIncompleteMultipartUpload`. `GET` on a bucket without rules returns `404 NoSuchLifecycleConfiguration`.

The `hangar` CLI talks to the admin API and uses its own JSON shape:

```bash
cat > rules.json <<'EOF'
{"rules":[{"id":"logs","enabled":true,"prefix":"logs/","expiration_days":30,"abort_multipart_after_days":2}]}
EOF

hangar bucket lifecycle set --file rules.json photos
hangar bucket lifecycle get photos
hangar bucket lifecycle delete photos
```

## Supported elements

| Element | Status |
|---|---|
| `Rule.ID` | Supported |
| `Rule.Status` (`Enabled` / `Disabled`) | Supported |
| `Rule.Prefix` and `Rule.Filter.Prefix` | Supported |
| `Rule.Expiration.Days` | Supported |
| `Rule.AbortIncompleteMultipartUpload.DaysAfterInitiation` | Supported |
| `Filter.Tag`, `Filter.And`, `Filter.ObjectSizeGreaterThan`, `Filter.ObjectSizeLessThan` | Not supported |
| `Expiration.Date`, `Expiration.ExpiredObjectDeleteMarker` | Not supported |
| `NoncurrentVersionExpiration`, `Transition`, `NoncurrentVersionTransition` | Not supported |

Unsupported elements are ignored, not rejected. A rule that uses only `Filter.Tag` therefore matches every key; do not rely on it.

## How rules apply

- **Expiration.** Each object is matched against the enabled rules that have `Expiration.Days`. When several prefixes match, the longest prefix wins. An object is expired once its age since last write reaches that number of days.
- **Versioned buckets.** Expiration works like a `DELETE` without `versionId`: it adds a delete marker on top of the current version and keeps older versions. Delete markers are never expired. Versions under [Object Lock](/docs/s3/object-lock/) are never removed; an expired locked object in an unversioned bucket is skipped.
- **Stale multipart uploads.** Hangar takes the largest `DaysAfterInitiation` among the enabled rules and aborts every upload in the bucket that was started longer ago than that, whatever its key.

Disk space held by expired objects and aborted uploads is reclaimed afterwards by garbage collection.

## When rules run

The scheduler is off by default. Turn it on in the server configuration:

```toml
[lifecycle]
enabled = true
interval_hours = 24
```

`interval_hours` defaults to `24`. The first run happens one interval after the server starts.

To run a pass now, whether the scheduler is on or not:

```bash
hangar bucket lifecycle run

curl -X POST "http://127.0.0.1:8080/admin/lifecycle/run" \
  -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN"
```

The response reports what the pass did:

```json
{
  "BucketsScanned": 3,
  "ObjectsExpired": 142,
  "MultipartsAborted": 2
}
```

## Limits

- Expiration only acts on current versions. Noncurrent versions and expired delete markers are not cleaned up by lifecycle; delete them by `versionId`.
- Rules filter by key prefix only, not by tag or object size.
- No storage-class transitions: Hangar has a single storage class.
- In cluster mode, the scheduled pass runs on one node only, the active node with the lowest id.

Next: encrypt objects at rest with [Encryption](/docs/s3/encryption/).
