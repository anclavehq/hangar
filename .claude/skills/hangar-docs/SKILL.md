---
name: hangar-docs
description: >
  Keep the Hangar public website and docs (website/, Astro + Starlight) true to the code. Use in the
  Hangar repo whenever a change touches user-visible behaviour (CLI command or flag, config key,
  default, HTTP or S3 API, limit, status), when preparing a release, when the user asks to audit or
  update the docs, or when adding a page. Also governs what must never be published.
---

# Hangar docs

The public docs live in `website/src/content/docs/` and are the source of truth for users. `docs/` at the
repo root is gitignored and private: never link to it, never copy private notes from it into `website/`.

The docs describe the latest stable release only. There are no "since vX.Y" tags: changes go in the
changelog page.

## Trust order

1. The code on the release tag (or `main` when shipping the next release).
2. `git log` between the previous tag and now.
3. The existing docs, which are assumed stale until checked.

Every claim written or kept must be checked against the code: read the flag definition, the config
struct, the handler. Never write a flag, key, default, limit or error message from memory.

## Mode 1: a change was made

Run this before the change is considered done.

1. List touched paths: `git diff --name-only <base>...HEAD`.
2. Map them to doc surfaces with the table below.
3. Grep `website/src/content/docs/` for every renamed or changed identifier (flag, key, endpoint,
   header, metric name) and fix each hit.
4. Update the cross-page facts listed under "Facts that live in several places".
5. Add a changelog entry for the change.
6. Build: `cd website && pnpm run build`. A broken link or build error blocks the change.

| Code path | Doc surface |
|---|---|
| `cmd/<name>/` | CLI reference page for that command, plus any guide that runs it |
| `internal/config/` | Configuration reference: key, type, default, env var, validation rule from `validate.go` |
| `internal/api/s3/` | S3 API reference, S3 compatibility matrix, the matching feature page |
| `internal/api/http/` | HTTP / admin API reference |
| `internal/api/metrics/`, `internal/service/metrics/` | Metrics page: metric names, labels, port |
| `internal/service/<feature>/` | The feature page (lifecycle, scrub, backup, sse, audit, accesslog...) |
| `internal/cluster/` | Cluster pages; keep the Beta status unless the user says otherwise |
| `Dockerfile`, release config | Deploy pages, image name, ports |

## Mode 2: full audit

Use for a release or when the user asks for an audit. Work page by page and report per page.

For each page:
1. Extract every factual claim: commands, flags, keys, defaults, limits, endpoints, statuses, versions.
2. Check each one against the code and mark it correct, wrong, or unverifiable.
3. Fix wrong claims. Delete claims about removed behaviour. Ask the user about unverifiable ones.
4. Check the page contradicts no other page (see the list below).
5. List undocumented features found in the code (a CLI command, a config key with no page).

Report: pages checked, claims fixed, contradictions found, gaps found, what stays unverified.

## Facts that live in several places

These drift first. When one changes, update all of them in the same change.

- Current version: landing badge, header badge, footer, install commands.
- Feature status (Stable / Beta / Not supported): landing, S3 compatibility matrix, the feature page.
- Benchmark figures: landing and the benchmarks page come from the same run; republish both together.
- Ports and image name: landing quickstart, Quickstart page, Docker page.
- S3 support: landing excerpt and the full matrix must agree.

## Never publish

- Internal mechanisms that would let a competitor copy the core: chunk ID or hash scheme, dedup
  algorithm, on-disk format and file layout, Pebble key layout, tuning internals. Describe what the
  user gets (deduplication, integrity checks, encryption), not how it is built.
- Benchmark numbers that are not from a reproducible run. Every published number names the date,
  commit, hardware, dataset and command. Sample or placeholder numbers never reach the live site.
- Anything from `docs/`, internal audits, roadmap phases or private notes.
- The name "sowa" outside the license and GitHub links. The brand on the site is Hangar alone.

## Structure

Sidebar groups, in order: Start, Deploy, Configure, S3 features, Operate, Cluster (Beta), Reference,
Project. A new page goes in the group matching what the operator is doing, never in a catch-all group.

There is no Limitations page and no Roadmap page. A limit lives in a short "Limits" section of the page
for the feature it concerns. The roadmap lives on GitHub, not on the site.

State limits and Beta status plainly, once, in the body. No warning banners, no caution asides for
maturity, no "honest status" framing: the docs describe what Hangar does.
Each page has a one-sentence `description`, opens with what the reader will have at the end, and ends
with a link to the next logical page.

## Writing

- English only, plain and direct, active voice, second person.
- Load the `writing-style` skill before rewriting a page.
- Commands must run as written: real image name, real ports, real flags.
- Status words are fixed: Stable, Beta, In progress, Not supported.

## Visual system

Use the existing tokens in the site CSS: concrete greys, a single safety-orange accent `#FF5F1F`
(text uses the darker accent token in light mode), Archivo for display, Inter for body, JetBrains Mono
for code and labels. Square corners, 1px borders, no shadows. Do not add colors, fonts or component
styles outside the tokens; extend the tokens first if something is missing.
