---
title: Object versioning
description: Keep every version of an object, read or restore old versions, and undo deletes.
---

With versioning enabled on a bucket, every write keeps the previous data as an older version and every delete becomes reversible. You can list versions, read any of them by ID, and restore an object by removing its delete marker.

A bucket is in one of three states: unversioned (never configured), `Enabled` or `Suspended`. Once versioning has been enabled, the bucket can be suspended but never goes back to unversioned.

## Enable versioning

With the AWS CLI:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-bucket-versioning --bucket photos \
  --versioning-configuration Status=Enabled
```

This sends the standard `PUT /:bucket?versioning` request:

```xml
<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Status>Enabled</Status>
</VersioningConfiguration>
```

`Status` must be `Enabled` or `Suspended`. Any other value returns `400 IllegalVersioningConfigurationException`. The S3 key needs the `write` permission.

You can also use the `hangar` CLI or the admin API on the HTTP port:

```bash
hangar bucket versioning --status enabled photos

curl -X PUT "http://127.0.0.1:8080/admin/buckets/photos/versioning" \
  -H "Authorization: Bearer $HANGAR_ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"enabled": true}'
```

The CLI accepts `--status enabled` or `--status suspended`.

## Read the current state

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-bucket-versioning --bucket photos
```

The response holds `<Status>Enabled</Status>`, `<Status>Suspended</Status>`, or no `Status` at all if versioning was never configured.

## Suspend versioning

Set `Status=Suspended` (or `--status suspended`, or `{"enabled": false}` on the admin API). New writes stop getting version IDs and follow S3 rules:

- A PUT writes the `null` version. It replaces the previous `null` version of the key, if any, and keeps every version that has a real ID.
- A DELETE without `versionId` writes a delete marker with version ID `null`, replacing the existing `null` version.
- Existing versions stay listable and readable with `versionId`, including `versionId=null`.
- Object Lock still applies: a `null` version under retention or legal hold cannot be replaced or deleted.

Objects written before versioning was first enabled are the `null` version of their key. Enabling versioning keeps them as `versionId=null` instead of discarding them on the next PUT.

## List versions

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api list-object-versions --bucket photos --prefix reports/
```

`GET /:bucket?versions` accepts `prefix`, `delimiter`, `key-marker`, `version-id-marker`, `max-keys` and `encoding-type=url`.

The response lists `<Version>` and `<DeleteMarker>` entries, newest first within each key. Each entry carries `Key`, `VersionId`, `IsLatest`, `LastModified` and `Owner`; versions also carry `ETag`, `Size` and `StorageClass`. With a `delimiter`, grouped keys come back as `CommonPrefixes`. When `IsTruncated` is true, pass `NextKeyMarker` and `NextVersionIdMarker` back as `key-marker` and `version-id-marker` to get the next page.

## Read a specific version

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-object --bucket photos --key report.csv \
  --version-id <version-id> report-old.csv
```

`GET` and `HEAD` accept `?versionId=<id>`. Without `versionId`, a key whose latest version is a delete marker returns `404 NoSuchKey`. Responses carry the version in `x-amz-version-id`.

## Delete a specific version and undo a delete

On a versioned bucket, a DELETE without `versionId` adds a delete marker and removes nothing. A DELETE with `versionId` permanently removes that one version.

When the removed version is the current one, the newest remaining version becomes current. Removing the delete marker at the top of the stack is how you undelete an object:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api delete-object --bucket photos --key report.csv --version-id <delete-marker-id>

aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-object --bucket photos --key report.csv report.csv
```

If the newest remaining version is itself a delete marker, the key stays deleted. If no version remains, the key disappears from the bucket.

## Limits

- `MFA Delete` is not supported. `MfaDelete` in the request body is ignored.
- Lifecycle rules act on current versions only. There is no `NoncurrentVersionExpiration`, so old versions stay until you delete them by `versionId`.
- A bucket with [Object Lock](/docs/s3/object-lock/) cannot be suspended: the request gets `409 InvalidBucketState`.

Next: protect versions from deletion with [Object Lock](/docs/s3/object-lock/).
