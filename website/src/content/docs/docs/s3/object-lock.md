---
title: Object Lock
description: Protect object versions from deletion and overwrite with retention periods and legal holds.
---

Object Lock makes object versions write-once: a version under retention or legal hold cannot be deleted until the retention date passes or the hold is removed. You can set a default retention for a bucket, lock objects at upload time, and change retention on existing versions.

Two retention modes are supported. `GOVERNANCE` can be overridden by an S3 key with the `admin` permission. `COMPLIANCE` cannot be shortened or removed by anyone while it is active. A legal hold has no date and blocks deletion until it is turned off.

## Enable Object Lock on a bucket

The simplest way is to turn it on when you create the bucket. `CreateBucket` with `x-amz-bucket-object-lock-enabled: true` creates a bucket with versioning enabled and Object Lock on, without a default retention rule:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api create-bucket --bucket records --object-lock-enabled-for-bucket
```

The header is ignored when the bucket already exists. Add a default rule later with `PutObjectLockConfiguration`.

On an existing bucket, Object Lock requires versioning. Enable versioning first, then send the lock configuration:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-bucket-versioning --bucket records \
  --versioning-configuration Status=Enabled

aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-object-lock-configuration --bucket records \
  --object-lock-configuration '{
    "ObjectLockEnabled": "Enabled",
    "Rule": { "DefaultRetention": { "Mode": "GOVERNANCE", "Days": 30 } }
  }'
```

This is `PUT /:bucket?object-lock` with the standard XML body:

```xml
<ObjectLockConfiguration>
  <ObjectLockEnabled>Enabled</ObjectLockEnabled>
  <Rule>
    <DefaultRetention>
      <Mode>GOVERNANCE</Mode>
      <Days>30</Days>
    </DefaultRetention>
  </Rule>
</ObjectLockConfiguration>
```

`Rule` is optional. `DefaultRetention` takes `Mode` plus `Days`, `Years`, or both. Once Object Lock is enabled on a bucket it cannot be turned off; you can only replace the default rule.

Errors:

- `409 InvalidBucketState`: versioning is not enabled on the bucket.
- `400 InvalidArgument`: `ObjectLockEnabled` is not `Enabled`, the mode is not `GOVERNANCE` or `COMPLIANCE`, or `Days` and `Years` are both missing, zero or negative.

`GET /:bucket?object-lock` (`aws s3api get-object-lock-configuration`) returns the configuration, or `404 ObjectLockConfigurationNotFoundError` if Object Lock was never enabled.

The `hangar` CLI does the same through the admin API:

```bash
hangar bucket object-lock set records --default-mode GOVERNANCE --default-days 30
hangar bucket object-lock get records
```

## Lock objects at upload

Three request headers are read on `PutObject`, `CopyObject` and `CreateMultipartUpload` (applied when the upload completes):

| Header | Value |
|---|---|
| `x-amz-object-lock-mode` | `GOVERNANCE` or `COMPLIANCE` |
| `x-amz-object-lock-retain-until-date` | RFC 3339 timestamp, for example `2027-01-01T00:00:00Z` |
| `x-amz-object-lock-legal-hold` | `ON` or `OFF` |

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-object --bucket records --key invoice-0042.pdf --body invoice-0042.pdf \
  --object-lock-mode COMPLIANCE \
  --object-lock-retain-until-date 2027-01-01T00:00:00Z
```

Mode and retain-until date must be sent together, otherwise the request fails with `400 InvalidArgument`. Legal hold is independent of retention. Sending any of these headers to a bucket without Object Lock returns `400 InvalidRequest`.

When the bucket has a default retention rule, every new object written without a mode gets the default mode and a retain-until date computed from the write time. This covers `PutObject`, POST policy uploads, `CopyObject` and `CompleteMultipartUpload`. A year counts as 365 days. Legal hold is never applied by default. `CopyObject` does not copy the lock settings of the source.

`GetObject` and `HeadObject` return the mode, the retain-until date and, when it is on, the legal hold in the same headers.

## Change retention and legal hold

| Request | AWS CLI | Effect |
|---|---|---|
| `PUT /:bucket/:key?retention` | `put-object-retention` | Set mode and `RetainUntilDate` |
| `GET /:bucket/:key?retention` | `get-object-retention` | Read retention, or `404 NoSuchObjectLockConfiguration` if none |
| `PUT /:bucket/:key?legal-hold` | `put-object-legal-hold` | Set legal hold `ON` or `OFF` |
| `GET /:bucket/:key?legal-hold` | `get-object-legal-hold` | Read legal hold status |

All four accept `?versionId=` to target one version. Without it, the current version is used. The `PUT` requests need the `write` permission and fail with `400 InvalidRequest` on a bucket without Object Lock.

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-object-legal-hold --bucket records --key invoice-0042.pdf \
  --legal-hold Status=ON
```

Rules for changing retention while it is still active:

- `COMPLIANCE`: you can extend the date. Shortening it or switching to `GOVERNANCE` returns `403 AccessDenied`, for every key.
- `GOVERNANCE`: any key with `write` can extend the date or switch to `COMPLIANCE`. Shortening it requires `x-amz-bypass-governance-retention: true` on a request signed by a key with the `admin` permission and access to the bucket.

Once the retain-until date has passed, the version is no longer protected and any new retention can be set.

## What is blocked

| Action | Result |
|---|---|
| `DeleteObject` without `versionId`, versioning enabled | Succeeds: adds a delete marker, the locked version stays |
| `DeleteObject` with `versionId` of a locked version | `403 AccessDenied` |
| `DeleteObjects` including a locked version | `AccessDenied` for that entry in the result |
| `PutObject`, `CopyObject`, `CompleteMultipartUpload` on a locked key, versioning enabled | Succeeds: a new version is written, the locked one stays |
| `PutObject`, `CopyObject`, `CompleteMultipartUpload` replacing a locked `null` version, versioning suspended | `403 AccessDenied` |
| `DeleteObject` without `versionId` on a locked `null` version, versioning suspended | `403 AccessDenied` |
| [Replication](/docs/s3/replication/) write that reuses the id of a locked version | `403 AccessDenied`; the same object sent again succeeds and changes nothing |

Under `GOVERNANCE`, `DeleteObject` and `DeleteObjects` honour `x-amz-bypass-governance-retention: true` when the request is signed by a key with the `admin` permission and access to the bucket. From any other key the header is ignored. `COMPLIANCE` retention and legal holds cannot be bypassed; turn the hold off with `put-object-legal-hold --legal-hold Status=OFF` first.

Lifecycle expiration goes through the same checks. On a versioned bucket it adds a delete marker and never removes a locked version.

## Limits

- Versioning cannot be suspended once Object Lock is on: the request gets `409 InvalidBucketState`. Buckets suspended before this rule existed still refuse writes and deletes of locked `null` versions, as shown above.

Next: expire objects automatically with [Lifecycle](/docs/s3/lifecycle/).
