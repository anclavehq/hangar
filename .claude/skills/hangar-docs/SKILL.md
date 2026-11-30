---
name: hangar-docs
description: >
  Keep the Hangar docs (website/, Astro + Starlight) true to the code. Use in the Hangar repo whenever
  a change touches user-visible behaviour (CLI, config, API, limit, status), before a release, or when
  asked to audit or add a docs page.
---

# Hangar docs

Docs live in `website/src/content/docs/` and describe the latest release. `docs/` at the repo root is
private: never link or copy from it.

## After a change

1. Check every claim against the code (flag definition, config struct, handler), never from memory.
2. Grep the docs for each changed name (flag, key, endpoint, header, metric) and fix every hit.
3. Keep repeated facts in sync: version, feature status, ports and image name, S3 support on the
   landing page and in the compatibility matrix.
4. Add a line to the changelog's Unreleased section; breaking changes go under Breaking.
5. `cd website && pnpm run build` must pass.

## Pages

- Sidebar groups: Start, Deploy, Configure, S3 features, Operate, Cluster (Beta), Reference, Project.
- No Limitations or Roadmap page: limits go in a short Limits section of the feature page.
- No warning banners or maturity disclaimers; state limits and Beta status once, plainly.
- English, direct, second person. Commands must run as written.
- Use the existing CSS tokens only.
