---
title: Verify a release
description: Check the signature, the build provenance and the software bill of materials of a Hangar release before you run it.
---

Every release is built by the GitHub Actions workflow `release.yml` from the tagged commit. The workflow signs the container image and the checksums of the binaries, attaches a build provenance attestation to each archive, and publishes a software bill of materials (SBOM). Nothing is signed with a long-lived key: the signatures use the identity of the workflow, recorded in the public Sigstore transparency log.

You need [`cosign`](https://docs.sigstore.dev/cosign/) and, for the provenance, the [GitHub CLI](https://cli.github.com/).

## Container image

Replace `v0.17.0` with the version you run:

```sh
cosign verify ghcr.io/anclavehq/hangar:v0.17.0 \
  --certificate-identity-regexp '^https://github.com/anclavehq/hangar/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The command fails if the image was not signed by that workflow. To pin what you run, deploy by digest instead of by tag: `cosign verify` prints the digest it checked.

The image also carries a provenance attestation and an SBOM, readable with `docker buildx imagetools inspect ghcr.io/anclavehq/hangar:v0.17.0 --format '{{ json .SBOM }}'`.

## Binaries

Download the archive for your platform together with `SHA256SUMS`, `SHA256SUMS.sig` and `SHA256SUMS.pem` from the release page, then:

```sh
cosign verify-blob SHA256SUMS \
  --signature SHA256SUMS.sig --certificate SHA256SUMS.pem \
  --certificate-identity-regexp '^https://github.com/anclavehq/hangar/\.github/workflows/release\.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

sha256sum --check --ignore-missing SHA256SUMS
```

The first command proves the checksum file comes from the release workflow, the second that your archive matches it. To check the build provenance of the archive itself:

```sh
gh attestation verify hangar_v0.17.0_linux_amd64.tar.gz --repo anclavehq/hangar
```

## Software bill of materials

`hangar_<version>_sbom.spdx.json` on the release page lists every Go module compiled into the binaries, in SPDX format. Feed it to your vulnerability scanner, for example `grype sbom:hangar_v0.17.0_sbom.spdx.json`.

## Report a vulnerability

See the [security policy](https://github.com/anclavehq/hangar/security/policy).
