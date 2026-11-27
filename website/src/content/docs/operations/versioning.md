---
title: Object versioning
description: Enable versioning, list versions, restore previous versions, and inspect delete markers.
---

Hangar supports per-bucket object versioning with the three S3 states: unversioned (never configured), `Enabled` and `Suspended`. When enabled, every PUT/DELETE produces a new version instead of overwriting in place. Deletes insert a "delete marker" as the latest version; reads still succeed against prior versions by passing `versionId`.

## Enable versioning

Standard S3 XML on `PUT /:bucket?versioning`:

```xml
<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Status>Enabled</Status>
</VersioningConfiguration>
```

Or via the native admin API:

```bash
curl -X PUT "http://localhost:8080/admin/buckets/mybucket/versioning" \
  -H "Content-Type: application/json" \
  -d '{"enabled": true}'
```

## Suspend versioning

`Status: Suspended` (or `{"enabled": false}` on the admin API) stops creating new version IDs. It follows S3 semantics:

- A PUT writes the `null` version: it replaces the previous `null` version of the key, if any, and keeps every version with a real ID.
- A DELETE without `versionId` writes a delete marker whose version ID is `null`, replacing the existing `null` version.
- Existing versions stay listable and readable with `versionId`, including `versionId=null`.
- Object Lock still applies: a `null` version under retention or legal hold cannot be replaced or deleted.

Objects written before versioning was ever enabled are the `null` version of their key. Enabling versioning keeps them as `versionId=null` instead of discarding them on the next PUT.

## Read current config

```
GET /:bucket?versioning
```

Returns `<Status>Enabled</Status>`, `<Status>Suspended</Status>`, or an empty `<VersioningConfiguration/>` if versioning was never enabled.

## List versions

```
GET /:bucket?versions
```

Query parameters: `prefix`, `delimiter`, `key-marker`, `version-id-marker`, `max-keys`.

Response interleaves `<Version>` and `<DeleteMarker>` entries. Each entry carries `Key`, `VersionId`, `IsLatest`, `LastModified` (and for non-marker versions: `ETag`, `Size`, `StorageClass`).

Pagination uses `NextKeyMarker` + `NextVersionIdMarker` when `IsTruncated` is true.

## Read a specific version

```
GET  /:bucket/:key?versionId=<id>
HEAD /:bucket/:key?versionId=<id>
```

A read against the current version (no `versionId`) returns `404 NoSuchKey` if a delete marker tops the version stack. Pass the explicit `versionId` to restore-read older data.

## Delete a specific version

```
DELETE /:bucket/:key?versionId=<id>
```

Deleting an explicit version removes only that version. Deleting without `versionId` on a versioned bucket inserts a new delete marker.

When the deleted version is the current one, the newest remaining version (by last-modified time) becomes current. Removing the delete marker on top of the stack is how you undelete an object:

```bash
aws s3api delete-object --bucket mybucket --key report.csv --version-id <delete-marker-id>
aws s3api get-object --bucket mybucket --key report.csv out.csv   # previous version again
```

If the newest remaining version is itself a delete marker, the key stays deleted. If no version remains, the key disappears.

## Interaction with Object Lock

Object Lock requires versioning to be enabled on the bucket. See [Object Lock](/operations/object-lock/).
