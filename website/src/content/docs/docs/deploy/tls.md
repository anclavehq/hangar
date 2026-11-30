---
title: TLS and reverse proxy
description: Serve Hangar over HTTPS with its built-in TLS or behind a reverse proxy such as Caddy or nginx.
---

This page shows you two ways to serve Hangar over HTTPS: let Hangar terminate TLS itself, or run it on plain HTTP behind a reverse proxy that does.

## Native TLS

Set a certificate and a private key in the `[tls]` section:

```toml
[tls]
cert_file = "/data/tls/fullchain.pem"
key_file  = "/data/tls/privkey.pem"
```

The same keys can come from `HANGAR_TLS_CERT_FILE` and `HANGAR_TLS_KEY_FILE`. With both set, Hangar serves the admin API (`[api] bind_addr`) and the S3 API (`[s3] bind_addr`) over TLS on their usual ports. There is no separate HTTPS port and no plain HTTP fallback on those ports.

- Both files are PEM. Put the full chain in `cert_file`.
- Setting only one of the two keys, or pointing at a file that does not exist, makes the server refuse to start.
- The minimum protocol version is TLS 1.2.
- The S3 API adds a `Strict-Transport-Security` header to its responses when TLS is on.
- The certificate is loaded at startup. After you renew it, restart the server.
- The [metrics](/docs/operate/metrics/) listener and the cluster listener do not use this certificate. Metrics stay on plain HTTP; cluster traffic has its own TLS settings, described in [Cluster](/docs/cluster/overview/).

The container `HEALTHCHECK` and `hangar healthcheck` switch to HTTPS on their own when `[tls]` is set. They do not verify the certificate, so a self-signed or internal certificate does not mark the container unhealthy.

Clients then use `https://`:

```sh
aws --endpoint-url https://s3.example.com:9000 s3 ls
```

The CLI needs the HTTPS URL too, for example `HANGAR_SERVER=https://localhost:8080`. Unlike the health check, it verifies the certificate against the name in the URL: for a self-signed or internal certificate, pass the CA bundle with `--ca-file`.

## Behind a reverse proxy

Leave `[tls]` empty and let the proxy handle certificates. This is the simpler choice when the proxy already renews certificates for you, or when you want Hangar on standard port `443`.

Keep these rules for the S3 API:

- **Forward the original `Host` header.** SigV4 signatures cover the host, so a rewritten `Host` makes every request fail with a signature error.
- **Do not limit or buffer request bodies.** Objects can be large and multipart parts are streamed.
- **Do not change the request path or query string**, including its encoding. They are part of the signature.
- For [virtual-host addressing](/docs/s3/virtual-host/), route the wildcard name `*.s3.example.com` to Hangar and use a wildcard certificate.

The S3 API listens on every interface by default. Bind it to loopback or a private network so clients cannot bypass the proxy, for example `[s3] bind_addr = "127.0.0.1:9000"` or `HANGAR_S3_BIND_ADDR=127.0.0.1:9000`.

### Caddy

Caddy forwards the `Host` header and streams bodies by default:

```text
s3.example.com {
	reverse_proxy 127.0.0.1:9000
}
```

### nginx

```nginx
server {
    listen 443 ssl;
    server_name s3.example.com;

    ssl_certificate     /etc/letsencrypt/live/s3.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/s3.example.com/privkey.pem;

    client_max_body_size 0;
    proxy_request_buffering off;
    proxy_buffering off;

    location / {
        proxy_pass http://127.0.0.1:9000;
        proxy_set_header Host $host;
        proxy_http_version 1.1;
    }
}
```

### What changes behind a proxy

Hangar does not read `X-Forwarded-For` or similar headers. It sees the proxy's address as the client address. Two things follow:

- [Rate limiting](/docs/configure/configuration/#rate_limit) and the throttling of failed admin authentication on the admin API count all clients behind the proxy as one.
- The [audit log](/docs/operate/audit/) and [bucket access logs](/docs/s3/bucket-logging/) record the proxy's address.

## Exposing the admin API

The admin API on port `8080` requires the admin token, but it controls every bucket and key. It listens on `127.0.0.1:8080` by default: keep it on loopback or a private network. If you must reach it remotely, put it behind the proxy with an extra access control such as an IP allowlist or client certificates.

## Next

Tune the server: [Configuration](/docs/configure/configuration/).
