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
hangar bucket create --public mysite
```

Or for an existing bucket:

```sh
hangar bucket public mysite
```

`hangar bucket public --off mysite` makes it private again. These commands use the admin API and need `HANGAR_ADMIN_TOKEN`.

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

A body without `IndexDocument.Suffix` is rejected with `400 InvalidArgument`. `GET /mysite?website` returns the configuration, or `404 NoSuchWebsiteConfiguration` if there is none. `DELETE /mysite?website` removes it.

## What visitors get

For anonymous requests to a public bucket with a website configuration:

| Request                       | Response                                              |
|-------------------------------|-------------------------------------------------------|
| `GET /mysite/`                | `index.html`, `200`                                   |
| `GET /mysite/docs/`           | `docs/index.html`, `200`                              |
| `GET /mysite/app.js`          | `app.js`, `200`                                       |
| `GET /mysite/missing.html`    | `error.html` with status `404`                        |
| Missing key, no error document | `404 NoSuchKey`                                      |
| Directory path whose index document is missing | `404 NoSuchKey`                      |

`GET /mysite/docs` without the trailing slash looks up the key `docs`, not `docs/index.html`, and falls back to the error document if that key does not exist.

Objects requested by their own key are served like any S3 `GetObject`: `Range` and conditional headers work, and the response carries `Cache-Control: public, max-age=3600` unless the object was uploaded with its own `Cache-Control`. Upload HTML, CSS and JavaScript with the right `Content-Type` so browsers render them.

Anonymous `GET` on the bucket root of a public bucket without a website configuration answers `403 AccessDenied`: public buckets do not list their keys.

## Limits

- `RoutingRules` and `RedirectAllRequestsTo` are not supported. They are ignored if present in the configuration.
- Index and error documents are sent whole, without `Range` or conditional handling and without a `Cache-Control` header.
- Index and error documents cannot be SSE-C encrypted, since an anonymous request carries no key. SSE-S3 objects are served normally.
- `HEAD` requests do not resolve index documents.

Next: put a single-page app behind its own host name with [Host a single-page app](/docs/s3/spa-hosting/).
