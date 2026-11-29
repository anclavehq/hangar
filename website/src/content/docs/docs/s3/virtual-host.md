---
title: Virtual-host addressing
description: Let clients address buckets by subdomain (bucket.s3.example.com) as well as by path.
---

This page shows you how to let clients reach a bucket at `https://<bucket>.s3.example.com/<key>` in addition to the default path-style `https://s3.example.com/<bucket>/<key>`.

Some SDKs default to virtual-host addressing, and it is what gives each [static website](/docs/s3/website/) its own host name.

## Enable it

Set `virtual_host_base` in the `[s3]` section of `config.toml`:

```toml
[s3]
enabled           = true
bind_addr         = ":9000"
virtual_host_base = "s3.example.com"
```

When `virtual_host_base` is empty, the default, Hangar uses path-style only.

When it is set, a request whose `Host` header ends in `.s3.example.com` is routed to the bucket named by the part before that suffix, with or without a port. `Host: photos.s3.example.com` and the path `/2024/cat.jpg` reach the object `2024/cat.jpg` in the bucket `photos`. Any other host, including `s3.example.com` itself, is handled path-style, so both styles work side by side.

SigV4 signatures are checked against the host and path the client signed, so signed requests and presigned URLs work in both styles.

## DNS and TLS

Point a wildcard record and the base name at Hangar:

```
*.s3.example.com  CNAME  hangar.example.net.
s3.example.com    A      203.0.113.10
```

For HTTPS you need a certificate that covers `*.s3.example.com` and `s3.example.com`. See [TLS and reverse proxy](/docs/deploy/tls/). If a reverse proxy sits in front of Hangar, it must pass the original `Host` header through.

## Configure clients

AWS SDK for Go v2:

```go
client := s3.NewFromConfig(cfg, func(o *s3.Options) {
    o.BaseEndpoint = aws.String("https://s3.example.com")
    o.UsePathStyle = false
})
```

AWS CLI:

```sh
aws configure set default.s3.addressing_style virtual
aws --endpoint-url https://s3.example.com s3 ls s3://photos/
```

MinIO client:

```sh
mc alias set hangar https://s3.example.com ACCESS_KEY SECRET_KEY --path off
```

## Limits

- A bucket whose name contains dots, such as `my.site`, maps to the host `my.site.s3.example.com`, which a wildcard certificate for `*.s3.example.com` does not cover. Use path-style for those buckets over HTTPS.
- Every host under the base is treated as a bucket name. Do not put other services on names under `virtual_host_base` if they reach Hangar's S3 port.

Next: serve a bucket as a site with [Static website hosting](/docs/s3/website/).
