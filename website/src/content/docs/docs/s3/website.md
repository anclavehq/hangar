---
title: Static website hosting
description: Serve a public bucket as a static website with an index document and an error document.
---

This page shows you how to serve a bucket as a static website: anonymous visitors get an index document for directory paths and a custom error page for missing keys.

## How it works

Two settings combine:

- A **public** bucket lets anyone `GET` and `HEAD` its objects without signing the request.
- A **website configuration** adds an index document, served for the bucket root and for paths ending in `/`, and an optional error document, served for missing keys.

Website behaviour applies only to anonymous requests. Signed requests to the same bucket behave as normal S3 calls.

## Make the bucket public

At creation:

```sh
hangar bucket create mysite --public
```

Or for an existing bucket:

```sh
hangar bucket public set mysite --enabled=true
```

`hangar bucket public set mysite --enabled=false` makes it private again. These commands use the admin API and need `HANGAR_ADMIN_TOKEN`.

## Set the website configuration

With the CLI:

```sh
hangar bucket website set --index index.html --error error.html mysite
hangar bucket website get mysite
hangar bucket website delete mysite
```

`--index` is required and `--error` is optional. Put the flags before the bucket name.

With an S3 client, send `PUT /mysite?website`:

```xml
<WebsiteConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <IndexDocument><Suffix>index.html</Suffix></IndexDocument>
  <ErrorDocument><Key>error.html</Key></ErrorDocument>
</WebsiteConfiguration>
```

A body without `IndexDocument.Suffix` is rejected with `400 InvalidArgument`, unless it holds `RedirectAllRequestsTo`. `GET /mysite?website` returns the configuration, or `404 NoSuchWebsiteConfiguration` if there is none. `DELETE /mysite?website` removes it.

The CLI sets the index and error documents only. Use an S3 client to set redirects and routing rules.

## What visitors get

For anonymous requests to a public bucket with a website configuration:

| Request                          | Response                                                  |
|----------------------------------|-----------------------------------------------------------|
| `GET /mysite/`                   | `index.html`, `200`                                       |
| `GET /mysite/docs/`              | `docs/index.html`, `200`                                  |
| `GET /mysite/docs`               | `302` to `/mysite/docs/` when `docs/index.html` exists    |
| `GET /mysite/app.js`             | `app.js`, `200`                                           |
| `GET /mysite/missing.html`       | `error.html` with status `404`                            |
| Missing key, no error document   | `404 NoSuchKey`                                           |

A directory path whose index document is missing is a missing key: it gets the error document, or `404 NoSuchKey`.

Index documents, error documents and objects requested by their own key go through the same read path as any S3 `GetObject`. `Range` and conditional headers work, and the response carries `Cache-Control: public, max-age=3600` unless the object was uploaded with its own `Cache-Control`. `HEAD` resolves index documents and redirects the same way as `GET`. Upload HTML, CSS and JavaScript with the right `Content-Type` so browsers render them.

Anonymous `GET` on the bucket root of a public bucket without a website configuration answers `403 AccessDenied`: public buckets do not list their keys.

## Redirect a single object

Upload an object with the `x-amz-website-redirect-location` header and website visitors get a `301` to that location instead of the object body:

```sh
aws --endpoint-url http://localhost:9000 s3api put-object \
  --bucket mysite --key old-page.html \
  --website-redirect-location /new-page.html
```

The value must start with `/`, `http://` or `https://`, and is limited to 2 KB. Other values are rejected with `400 InvalidArgument`. A path starting with `/` stays on the same site. `PutObject`, `CopyObject` and `CreateMultipartUpload` accept the header, and `GET` and `HEAD` return it. `CopyObject` does not carry it over from the source object: send it again on the copy.

Signed requests ignore the redirect and return the object.

## Redirect every request

To send all visitors to another host, for example from `www` to the apex domain, replace the index document with `RedirectAllRequestsTo`:

```xml
<WebsiteConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <RedirectAllRequestsTo>
    <HostName>example.com</HostName>
    <Protocol>https</Protocol>
  </RedirectAllRequestsTo>
</WebsiteConfiguration>
```

Every anonymous request gets a `301` to the same key on the new host: `GET /mysite/docs/a.html` goes to `https://example.com/docs/a.html`. `Protocol` is optional and defaults to the protocol of the request. `HostName` is required, and the configuration cannot hold an index document, an error document or routing rules next to it.

## Routing rules

Routing rules redirect requests that match a key prefix, an error, or both:

```xml
<WebsiteConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <IndexDocument><Suffix>index.html</Suffix></IndexDocument>
  <ErrorDocument><Key>error.html</Key></ErrorDocument>
  <RoutingRules>
    <RoutingRule>
      <Condition><KeyPrefixEquals>docs/</KeyPrefixEquals></Condition>
      <Redirect><ReplaceKeyPrefixWith>documents/</ReplaceKeyPrefixWith></Redirect>
    </RoutingRule>
    <RoutingRule>
      <Condition><HttpErrorCodeReturnedEquals>404</HttpErrorCodeReturnedEquals></Condition>
      <Redirect>
        <HostName>archive.example.com</HostName>
        <Protocol>https</Protocol>
        <HttpRedirectCode>302</HttpRedirectCode>
      </Redirect>
    </RoutingRule>
  </RoutingRules>
</WebsiteConfiguration>
```

With this configuration, `GET /mysite/docs/intro.html` gets a `301` to `/mysite/documents/intro.html` on the same host, and a missing key outside `docs/` gets a `302` to the same key on `https://archive.example.com` instead of the error document.

A rule has an optional `Condition` and a required `Redirect`.

| `Condition` element           | Matches                                                              |
|-------------------------------|----------------------------------------------------------------------|
| `KeyPrefixEquals`             | Requested keys that start with this prefix                          |
| `HttpErrorCodeReturnedEquals` | Requests that would end with this error status, `4XX` or `5XX`      |

A rule without a `Condition` matches every request. When both elements are set, both must match. Rules without an error code apply before the object lookup, rules with one apply when the lookup fails. In each case the first matching rule wins, in the order of the configuration. Hangar returns `404` as the error status for missing keys.

| `Redirect` element      | Effect                                                                            |
|-------------------------|-----------------------------------------------------------------------------------|
| `HostName`              | Host of the redirect. Defaults to the host of the request                         |
| `Protocol`              | `http` or `https`. Defaults to the protocol of the request                        |
| `ReplaceKeyPrefixWith`  | Replaces the `KeyPrefixEquals` prefix. An empty value removes the prefix          |
| `ReplaceKeyWith`        | Replaces the whole key                                                            |
| `HttpRedirectCode`      | Status of the redirect, a `3XX` code other than `300`. Defaults to `301`          |

Without `HostName`, the redirect stays on the bucket: on a path-style URL it keeps the `/mysite` prefix, on a virtual-host URL it does not.

`PUT /mysite?website` checks the rules and answers `400 MalformedXML` for a rule without `Redirect` or a `RedirectAllRequestsTo` without `HostName`, and `400 InvalidArgument` for an empty `Redirect` or `Condition`, both `ReplaceKeyPrefixWith` and `ReplaceKeyWith` in one rule, an unknown protocol, an out-of-range status code, or more than 50 rules.

## Limits

- Index and error documents cannot be SSE-C encrypted, since an anonymous request carries no key. SSE-S3 objects are served normally.
- Website requests always read the current version of an object.

Next: put a single-page app behind its own host name with [Host a single-page app](/docs/s3/spa-hosting/).
