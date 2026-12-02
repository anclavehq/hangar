---
title: FIPS 140 mode
description: Run Hangar with the FIPS 140-3 mode of the Go cryptographic module.
---

Hangar is written in Go, whose standard library includes a FIPS 140-3 cryptographic module. Turning it on restricts the cryptography Hangar uses (TLS, SigV4 signatures, SSE encryption, key derivation) to approved algorithms and runs the module self-tests at start. Set it in the environment of the server:

```sh
GODEBUG=fips140=on hangar server
```

In the container image, add `-e GODEBUG=fips140=on` to `docker run`.

## What it covers

- The full test suites of the S3 API, the SSE and KMS code, authentication and the storage layer pass with the mode on.
- Hangar uses MD5 only where the S3 protocol requires it: the `ETag` of an object, `Content-MD5` and the SSE-C key checksum. It is never used to authenticate anything.
- Deduplication and integrity use BLAKE3 and CRC checksums. They are not part of the Go cryptographic module, so the mode does not restrict them, and they are not used for authentication either.

## Limits

- Use `fips140=on`. The stricter `fips140=only` makes the server stop at the first MD5 call, so it cannot serve S3 requests.
- This is a build-level property of the Go module, not a certification of Hangar. Whether your compliance regime accepts it depends on the validation status of the Go module version in the binary, which you should check against the NIST CMVP list.
- The mode does not change what is stored: data already written stays readable.
