# Security policy

## Supported versions

Security fixes go to the latest release. While Hangar is before 1.0, older minor versions are not patched: upgrade to the latest release.

## Reporting a vulnerability

Do not open a public issue. Report it privately through GitHub: <https://github.com/anclavehq/hangar/security/advisories/new>.

Include the version, the configuration that matters, and the steps or request that reproduce the problem. A proof of concept helps but is not required.

You get an acknowledgement within 3 working days and a first assessment within 10. Fixes are released as soon as they are tested, and the advisory credits you unless you ask not to be named. Please keep the report private until a fixed release is out.

## What is in scope

The server, the CLI, the container image and the release artifacts. Out of scope: findings that need a malicious operator with write access to the configuration file or the data directory, and denial of service by an authenticated client that holds a key with the `admin` permission.

## Verifying a release

Every release is signed and carries build provenance and a software bill of materials. See [Verify a release](https://hangar.mth.lc/docs/deploy/verify/).
