# Removing the upstream s6 base-image dependency

Historical migration record: on 2026-06-28, the production Dockerfile stopped
pulling `rustdesk/rustdesk-server-s6`. This removed that one upstream image
dependency only; it did not establish project-wide upstream independence,
sovereignty, or a network-denied build.

## Rationale and result

The old image supplied s6-overlay and utilities alongside hbbs, hbbr, the API,
and the admin UI, which DeskForge already builds itself. The replacement uses
s6-overlay assets directly and builds `rustdesk-utils` from DeskForge source,
avoiding reliance on an upstream utility binary's key format or behavior.

The historical implementation used s6-overlay **3.2.3.0** with SHA-256-pinned
archives and the following base-image snapshot (versions and digests as recorded
on 2026-06-28; not re-verified current values):

| Image | Snapshot |
| --- | --- |
| `rust` | `1.92.0-bookworm@sha256:e90e846de4124376164ddfbaab4b0774c7bdeef5e738866295e5a90a34a307a2` |
| `golang` | `1.25.0-alpine@sha256:f18a072054848d87a8077455f0ac8a25886f2397f88bfdd222d6fafbb5bba440` |
| `node` | `20.20.2-bookworm@sha256:8f693eaa7e0a8e71560c9a82b55fd54c2ae920a2ba5d2cde28bac7d1c01c9ba5` |
| `alpine` | `3.24.1@sha256:28bd5fe8b56d1bd048e5babf5b10710ebe0bae67db86916198a6eec434943f8b` |

The then-current Dockerfile mapped target architecture for s6-overlay, built
`rustdesk-utils` for the musl target, and copied a custom port-based healthcheck
for API, hbbs, and hbbr. The full [archived migration result and verification
record](https://github.com/bashrusakh/DeskForge/blob/8b7e4cdc91e5478dd1a513c5cb876b85cbf5b51e/CHANGELOG.md#L243-L288)
records what was reported at the time; it is not evidence of a current build or
runtime check.

## Current operations

Use the canonical [deployment guide](DEPLOYMENT.md) for published-image install,
source-build commands, configuration, and upgrade guidance. This historical
record intentionally does not duplicate those instructions.
