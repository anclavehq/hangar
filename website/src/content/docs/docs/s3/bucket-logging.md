---
title: Bucket access logging
description: Record the requests made to a bucket as text log objects written to another bucket.
---

This page shows you how to record every request made to a bucket and have Hangar write those records as text objects into a target bucket you choose.

## Enable logging

Create the target bucket first; Hangar rejects a configuration whose target does not exist.

With the CLI:

```sh
hangar bucket create my-logs
hangar bucket logging set --target-bucket my-logs --target-prefix access/photos/ photos
hangar bucket logging get photos
hangar bucket logging delete photos
```

`--target-bucket` is required and `--target-prefix` is optional. Put the flags before the bucket name.

With an S3 client, send `PUT /photos?logging`:

```xml
<BucketLoggingStatus xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <LoggingEnabled>
    <TargetBucket>my-logs</TargetBucket>
    <TargetPrefix>access/photos/</TargetPrefix>
  </LoggingEnabled>
</BucketLoggingStatus>
```

To disable logging over S3, send the same call with `<BucketLoggingStatus/>` as the body. `GET /photos?logging` returns the current configuration. Deleting the source bucket removes its logging configuration.

## What gets logged

Hangar records requests that name the source bucket:

- every request signed with a valid access key, whatever its status;
- anonymous requests that succeed, such as reads from a [public bucket](/docs/s3/website/).

Requests that fail authentication and failed anonymous requests are not recorded. A bucket that logs to itself records nothing, and the log objects Hangar writes are never logged.

## Log objects

Hangar buffers records in memory and writes them out every 5 seconds, or as soon as 1,000 records are waiting for a bucket. Each write creates one object of up to 1,000 records with `Content-Type: text/plain`, at the key:

```
<TargetPrefix><YYYY-MM-DD-HH-MM-SS>-<16 hex characters>
```

The timestamp is the UTC write time. Pending records are written out when the server shuts down cleanly.

## Record format

One record per line, modelled on the S3 server access log format:

```
- <bucket> [<time>] <remote-ip> <access-key> <request-id> <operation> <key> "<method> <path> HTTP/1.1" <status> - <bytes-sent> <object-size> <total-ms> - "<user-agent>" "<referer>" -
```

- `<time>` is when the request started, in UTC, formatted `[02/Jan/2006:15:04:05 +0000]`.
- `<operation>` is the HTTP method.
- `<request-id>` matches the `x-amz-request-id` response header.
- `<access-key>` is `-` for anonymous requests.
- `<key>` is URI-encoded, and `-` for bucket-level requests.
- `<object-size>` is the full size of the object for `GET` and `HEAD`, including ranged reads, and the uploaded size for `PUT` and `POST`. It is `0` for bucket-level requests.
- An empty user agent or referer is written as `""`.

Example:

```
- photos [12/May/2026:08:14:03 +0000] 203.0.113.7 AKIAEXAMPLE 1a2b3c4d5e6f7081 GET cat.jpg "GET /photos/cat.jpg HTTP/1.1" 200 - 48213 0 3 - "aws-cli/2.15.0" "" -
```

## Limits

- Records wait in memory until they are written. A crash or hard kill loses the records not yet written.
- If a write to the target bucket fails, Hangar keeps the records and retries. It holds at most 100,000 waiting records per source bucket and drops the oldest beyond that, logging an error.
- If the target bucket is deleted, the waiting records for it are dropped.

Next: expire old log objects automatically with [Lifecycle](/docs/s3/lifecycle/).
