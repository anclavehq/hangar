---
title: Bucket and object tagging
description: Attach key-value tags to buckets and objects with the S3 tagging API or at upload time.
---

Tags are key-value pairs you attach to a bucket or to an object version. Hangar stores them and returns them through the standard S3 tagging API, so tools that label data by team, environment or owner work unchanged.

## Tag limits

These rules apply to bucket and object tags alike. A request that breaks one returns `400 InvalidTag`.

- At most 10 tags per bucket or object.
- Key: 1 to 128 bytes.
- Value: 0 to 256 bytes.
- No duplicate keys.

## Bucket tags

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-bucket-tagging --bucket photos \
  --tagging 'TagSet=[{Key=env,Value=prod},{Key=team,Value=platform}]'

aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-bucket-tagging --bucket photos

aws --endpoint-url http://127.0.0.1:9000 \
  s3api delete-bucket-tagging --bucket photos
```

These map to `PUT`, `GET` and `DELETE` on `/:bucket?tagging` with the standard body:

```xml
<Tagging xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <TagSet>
    <Tag><Key>env</Key><Value>prod</Value></Tag>
    <Tag><Key>team</Key><Value>platform</Value></Tag>
  </TagSet>
</Tagging>
```

A `PUT` replaces all tags of the bucket. `GET` on a bucket without tags returns `404 NoSuchTagSet`.

The `hangar` CLI does the same through the admin API:

```bash
hangar bucket tagging set --tag env=prod --tag team=platform photos
hangar bucket tagging get photos
hangar bucket tagging delete photos
```

## Object tags

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-object-tagging --bucket photos --key report.csv \
  --tagging 'TagSet=[{Key=status,Value=final}]'

aws --endpoint-url http://127.0.0.1:9000 \
  s3api get-object-tagging --bucket photos --key report.csv
```

`PUT`, `GET` and `DELETE` on `/:bucket/:key?tagging` use the same XML body. Add `versionId` to target one version of a versioned object; without it, the current version is used. `GET` on an object without tags returns an empty `TagSet`.

## Tags at upload time

`PutObject` and `CreateMultipartUpload` accept tags in the `x-amz-tagging` header as a URL-encoded query string:

```bash
aws --endpoint-url http://127.0.0.1:9000 \
  s3api put-object --bucket photos --key report.csv --body report.csv \
  --tagging 'env=prod&owner=data-team'
```

`CopyObject` keeps the source tags by default. Send `x-amz-tagging-directive: REPLACE` with `x-amz-tagging` to set new ones.

`GetObject` and `HeadObject` return `x-amz-tagging-count` when the object has tags.

## Limits

- Stored tags are used by [Lifecycle](/docs/s3/lifecycle/) filters. [Bucket policies](/docs/s3/bucket-policies/) can test the tag keys a request sends (`s3:RequestObjectTagKeys`), not the tags already stored on an object.

Next: let browsers call the bucket directly with [CORS](/docs/s3/cors/).
