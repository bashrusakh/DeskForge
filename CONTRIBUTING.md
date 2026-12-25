# Contributing to DeskForge

## Project Context

Repository: `bashrusakh/DeskForge` — default branch: `main`.
Follow [PROJECT_RULES.md](rules/PROJECT_RULES.md) for all contributions and [CONFIGURATION_RULES.md](rules/CONFIGURATION_RULES.md) for configuration and settings interface changes, and [UI_RULES.md](rules/UI_RULES.md) for all changes affecting user interfaces. Compliance with the applicable rules is mandatory. See [README.md](README.md) for the product overview and [GitHub Issues](https://github.com/bashrusakh/DeskForge/issues) for open work.

## Documentation map

- UI/UX and visual development → [UI_RULES.md](rules/UI_RULES.md)
- configuration and settings UI development → [CONFIGURATION_RULES.md](rules/CONFIGURATION_RULES.md)
- env-var table → [`.env.example`](.env.example); env semantics → [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)
- monorepo layout → [AGENTS.md](AGENTS.md)
- architecture and runtime flows → [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- database support and verification coverage → [docs/DATABASE-SUPPORT.md](docs/DATABASE-SUPPORT.md)
- licensing/resource-governance acceptance → [docs/LICENSING-ACCEPTANCE.md](docs/LICENSING-ACCEPTANCE.md); WebRTC acceptance → [docs/WEBRTC-ACCEPTANCE.md](docs/WEBRTC-ACCEPTANCE.md)
- schema/migration and dispatch contract → [API README](api/README.md); client builds → [Client Builder](github-build/README.md)
- OpenAPI contract and generated typed clients → [API README](api/README.md#interactive-api-documentation), [`packages/api-client`](packages/api-client/README.md)
- client ref and release lifecycle → [Client workflow lifecycle](docs/CLIENT-WORKFLOWS.md)
- fork maintenance → [docs/FORKS-AND-PINS.md](docs/FORKS-AND-PINS.md); pin and patch record → [`libs/hbb_common/UPSTREAM.md`](libs/hbb_common/UPSTREAM.md)

## Branch Model

- `main` is the protected default branch: direct push, force-pushes, and branch deletion are disabled.
- Every change goes through a Pull Request; one approving review is required when the repository policy requires review.
- Emergency hotfixes may temporarily change branch protection only via GitHub UI/admin action.

## Workflow

```bash
git checkout main
git pull --ff-only
git checkout -b feature/short-description
# or fix/, chore/, docs/
# edit, commit, validate
git push -u origin feature/short-description
gh pr create --fill
gh pr merge --squash --delete-branch
```

Merge happens after review and CI/checks pass.

Branch prefixes (loose convention, not enforced): `feature/` new functionality ·
`fix/` bug fix · `chore/` tooling, deps, CI, refactor without behavior change · `docs/` docs only.

## Getting Started

Prerequisites: Docker (`docker/Dockerfile`, root `compose.yaml`), Rust (`server/Cargo.toml`),
Go (`api/go.mod`) and Bun (`.bun-version`) for JavaScript packages. Bun is the JavaScript
package manager and runtime for build and test scripts; Node.js is not required. Bun installs
dependencies and blocks untrusted lifecycle scripts by default. Add a package to
`trustedDependencies` only after reviewing its script. Project installs pass `--ignore-scripts`;
native binaries come from the lockfiles' optional platform packages. External tool infrastructure
still runs on Node.js and cannot be removed from this repository: GitHub-hosted runners execute
JavaScript-based Actions on their bundled Node.js, the reusable workflows this repository calls
(`bashrusakh/.github`: compliance, triage) run Node-based tooling, the pinned
Renovate config validator is a Node-based container, and Playwright, used by the browser acceptance
tests, bundles its own Node.js driver. Working directories: repository root for Compose, `server/`,
`api/`, `admin-ui/`, `web-client-ui/` and `packages/api-client/`.

## Dev Commands

For root Compose commands, prepare `.env` with independent JWT and secret-encryption keys; see [manual setup](docs/DEPLOYMENT.md#manual-setup).

Published image (from repository root):

```bash
docker compose pull && docker compose up -d
```

Alternatively, build from source (from repository root; details and pull/tag safety in
[deployment docs](docs/DEPLOYMENT.md)):

```bash
docker compose -f compose.yaml -f docker/compose.source.yaml build rustdesk
docker compose -f compose.yaml -f docker/compose.source.yaml up --no-build --pull never -d
```

Rust (from repository root):

```bash
(cd server && cargo build --release && cargo clippy && cargo test)
(cd libs/hbb_common && cargo test)
```

Local Rust build metadata: `SOURCE_DATE_EPOCH` (default: `unknown`).
Wall-clock metadata is opt-in via `RUSTDESK_NON_REPRODUCIBLE_DEBUG=1`.

Rust SQLx uses runtime queries, so offline metadata is not required to build.
`server/schema.sql` is the canonical peer schema: `create_tables` loads it at
runtime, and the Docker build embeds it in the binary.

For component-specific development and tests:

- [Go API](api/README.md#build-and-test)
- [Admin UI](admin-ui/README.md#development)
- [Web Client UI](web-client-ui/README.md#development)
- [Shared API client](packages/api-client/README.md#regeneration)

After changing controllers or Swagger annotations, regenerate the OpenAPI
documents and the shared typed clients from the repository root:

```bash
(cd api && go run ./cmd/openapigen)
(cd packages/api-client && bun install --frozen-lockfile --ignore-scripts && bun run generate)
(cd packages/api-client && bun run check)
```

See [Interactive API documentation](api/README.md#interactive-api-documentation)
and [API client regeneration](packages/api-client/README.md#regeneration).

Run the installer and upgrade-flow contract tests against disposable directories
with stubbed downloads and Docker operations when Docker is unavailable:

```bash
sh -n install.sh
sh tests/install_test.sh
```

The documentation and environment drift guard runs from the repository root:

```bash
bun .github/scripts/check-docs-env.mjs
```

It checks duplicate `.env.example` assignments, bidirectional coverage between
operator environment settings and code/config/Compose/Docker/native sources,
local Markdown links and heading anchors, and schema version consistency across
`api/cmd/apimain.go`, `api/README.md` and `docs/DATABASE-SUPPORT.md`. Its unit
tests run with the other `.github/scripts` tests:

```bash
(cd .github/scripts && bun test --isolate --timeout 120000 check-docs-env.test.mjs)
```

The release manifest generator describes one release: its identity, the
expected schema version, the operator environment surface, the Compose
baseline and the release notes. It is derived from the repository itself, so
it cannot claim a version, an environment setting or a Compose baseline the
tree does not have, and it is published as a tag-pinned GitHub Release asset
for stable tags.

```bash
bun .github/scripts/release-manifest.mjs --check                     # validate against the repository
bun .github/scripts/release-manifest.mjs --tag v1.2.3 --commit <sha> --out release-manifest.json --metadata-out release-manifest.meta
(cd .github/scripts && bun test --isolate --timeout 120000 release-manifest.test.mjs)
```

The script also emits the shell-readable `release-manifest.meta` companion from
the same manifest object; the stable publish job uploads both assets.

`--check` runs in the always-run `changes` job. It fails when the manifest
drifts from the repository it describes: an irreversible migration that
`api/cmd/apimain.go` no longer declares (or no longer describes as dropping
data), an operator setting required by the code, configuration, Compose files,
Docker scripts or native sources that `.env.example` lacks (or a template key
no source declares), a missing Compose baseline file, an environment entry
whose active or secret classification disagrees with the raw template, or a
schema version that `api/README.md` and `docs/DATABASE-SUPPORT.md` do not
document.

## CI build order and cache

PR checks select jobs by changed paths; unknown paths or history require full CI.
Documentation-only changes skip image builds. Native image jobs run after
applicable source checks pass. The required `CI gate` reports the result.

Both publication channels require full source checks and native image smoke
tests on amd64 and arm64 in external-proxy and standalone modes. Automatic
beta publication after a release-relevant push to main supersedes older beta
runs; documentation-only changes do not trigger it. Stable releases are
independent of beta runs. See [image channels](docs/DEPLOYMENT.md#image-channels)
for the public tag contract.

Maintainer tasks:

- Rerun PR checks if the build queue overflows.
- Keep the 3-minute wait timer on the `release-debounce` GitHub environment
  (automatic beta only).
- To publish beta manually, dispatch Build with `beta=true` from the intended
  branch; the default dispatch validates without publishing.
- To publish a stable release, push a canonical `vMAJOR.MINOR.PATCH` Git tag on
  a commit in main history. Rerun the tag's Build workflow to retry; manual
  dispatch never publishes stable. Protect release tags from mutation/deletion.
- Set GHCR package visibility for the intended audience. Verify anonymous pulls
  for public packages; GitHub does not allow making them private again.

All manifest promotions share one serialized queue. Only the highest stable
Git version in main history can advance `stable` and `latest`; an older tag
still publishes its version-specific image. Prerelease tags do not trigger
stable publication.

See the [Build workflow](.github/workflows/build.yml) for job selection,
concurrency, cache policy and publication. Compare cold and warm runs before
claiming cache performance gains.

## Before Submitting

- Check `git status`, review the full diff, and make sure only intended files are included.
- Run the narrowest relevant tests/checks from repository evidence.
- If tests cannot run, report the exact command and exact error.

## Code Style

- Keep changes within the task scope and follow local code conventions. Discuss intentional behavior changes or unrelated refactors separately.
- Do not commit secrets, tokens, credentials, local-only config, logs, cache files, benchmark outputs, or generated runtime artifacts unless explicitly required.

## Commit Messages

Convention: `scope: short imperative summary` — English only, lowercase scope, short
imperative summary, no trailing period, one logical change per commit. Example scopes:
`admin-ui`, `api`, `server`, `docker`, `workflow`, `docs`, `chore`, `fix`.

## Pull Requests

PR titles follow the same scoped template as commit messages (`<scope>: <imperative summary>`),
e.g. `admin-ui: remove remaining legacy table and dialog remnants`,
`docker: build admin-ui inside production image`, `workflow: switch packer to single-binary output`.
Include in the PR body:

- summary
- why/context
- validation/tests run
- UI acceptance evidence required by [UI_RULES.md](rules/UI_RULES.md) for changes affecting user interfaces, including backend-driven changes

Do not mark work as ready if checks are unknown or failing. AI-assisted contributions
should include a co-author trailer when appropriate: `Co-Authored-By: opencode`.

## Triage labels

Labels are triage metadata, not a correctness determination or merge approval. Apply exactly one type label when opening an issue or pull request, subject to available labels:

- `bug` — something is broken or behaves incorrectly.
- `enhancement` — new functionality or a feature request.
- `documentation` — documentation-only change or doc issue.
- `question` — a usage or support question.
- `refactor` — internal change with no behavior change.
- `ci` — CI, build, or tooling change.

Automation-managed labels (do not apply by hand): `needs-info` and `duplicate`.
`confirmed` is not automation-managed — it records human or verification-owned confirmation
and must be applied only by maintainers or authorized triagers after relevant verification.
`priority-*` and other operational labels are maintainer-owned.

## Issues

Before opening an issue:

- Verify the problem against the current code/state and search existing issues if possible; keep it actionable and specific.
- Describe facts only; do not invent root cause — if root cause is only suspected, label it as a hypothesis.
- Include the category's relevant reproduction, expected behavior, affected component, environment/version, evidence, and constraints.

## Documentation Maintenance

Follow [PROJECT_RULES.md](rules/PROJECT_RULES.md) and the documentation map above.
Verify changed links, commands and claims against the implementation.

## Releases

Write release notes from the actual changes since the previous tag. Include relevant
user-visible, breaking, migration, compatibility, security, performance, default
and data-format changes. Review and complete automatically generated notes too.
Verify the published release's tag, title, notes and assets before completion.

<!-- carry-forward: bashrusakh/DeskForge@9017b71340563bced7ea6571f271087ceb4d692c; section: License & attribution (AGPL-3.0) -->
## License & attribution (AGPL-3.0)

See [LICENSE](LICENSE) and [NOTICE](NOTICE). The covered DeskForge distribution is
identified as **AGPL-3.0** because `server/` is AGPL-3.0 and is the strongest copyleft in
the covered bundle — this does not relicense separate or independent components, and the
recorded inventory is incomplete. See the [README license section](README.md#license). When adding files derived from upstream sources:

- **Keep** the upstream copyright header at the top of the file.
- **Append** your modification line below it, don't replace.
- New original files: standard AGPL header is fine; add yours.

See [NOTICE](NOTICE) for the recorded bundled components and their copyrights.
