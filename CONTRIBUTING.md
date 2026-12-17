# Contributing to DeskForge

## Project Context

Repository: `bashrusakh/DeskForge` — default branch: `main`.
Project purpose: [README.md](README.md). Current behavior is defined by the code and
its tests; open work is tracked in [GitHub Issues](https://github.com/bashrusakh/DeskForge/issues).

## Where facts live (cross-link, do not copy)

- env-var table → [`.env.example`](.env.example); env semantics → [docs/DEPLOYMENT.md](docs/DEPLOYMENT.md)
- monorepo layout → [AGENTS.md](AGENTS.md)
- schema/migration and dispatch contract → [API README](api/README.md); client builds → [Client Builder](github-build/README.md)
- fork maintenance → [docs/FORKS-AND-PINS.md](docs/FORKS-AND-PINS.md); pin and patch record → [`libs/hbb_common/UPSTREAM.md`](libs/hbb_common/UPSTREAM.md)

## Branch Model

- `main` is the protected default branch: direct push, force-pushes, and branch deletion are disabled.
- Every change goes through a Pull Request; one approving review is required when the repository policy requires review.
- Emergency hotfixes may temporarily change branch protection only via GitHub UI/admin action.
- This protects against accidental pushes to the wrong branch and keeps a clean history.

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
Go (`api/go.mod`), Node (`admin-ui/package.json`). Working directories: repository root for Compose,
`server/`, `api/`, and `admin-ui/`.

## Dev Commands

For the root Compose commands, first create `.env` from `.env.example` and set a
unique nonempty `RUSTDESK_API_JWT_KEY`; see [deployment setup](docs/DEPLOYMENT.md).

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
(cd server && SQLX_OFFLINE=true cargo build --release && \
  SQLX_OFFLINE=true cargo clippy && SQLX_OFFLINE=true cargo test)
(cd libs/hbb_common && cargo test)
```

Rust SQLx 0.6 uses committed `server/sqlx-data.json` for offline builds. When
changing checked queries or `server/schema.sql`, regenerate the metadata with:

```bash
cargo install sqlx-cli --version 0.6.3 --locked --no-default-features --features sqlite,rustls
(cd server && db=$(mktemp /tmp/deskforge-sqlx.XXXXXX) && \
  trap 'rm -f "$db"' EXIT && sqlite3 "$db" < schema.sql && \
  DATABASE_URL="sqlite://$db" cargo sqlx prepare -- --all-targets --locked)
```

Commit the generated JSON. CI verifies it against the canonical schema with
`cargo sqlx prepare --check`, then runs Rust tests in offline mode.

Go (from repository root):

```bash
(cd api && go build -o release/apimain cmd/apimain.go)
(cd api && GOWORK=off go vet ./...)
(cd api && GOWORK=off go test ./...)
```

Admin UI (install/build, from repository root):

```bash
(cd admin-ui && npm install && npm run build)
```

After installing dependencies, run the development server instead of the build command:

```bash
(cd admin-ui && npm run dev)
```

Web Client UI (install/build, from repository root):

```bash
(cd api/resources/web/js && npm ci)   # @core dependencies (shared source tree)
(cd web-client-ui && npm install && npm run build)
```

After installing dependencies, run the development server instead of the build command:

```bash
(cd web-client-ui && npm run dev)
```

`web-client-ui` imports the core from `api/resources/web/js/src` through the
`@core` alias, so that package's dependencies must be installed in its own
tree as well; CI and the Docker build do the same.

Redis integration tests/benchmarks are opt-in (`DESKFORGE_TEST_REDIS_ADDR`).

## CI build order and cache

Pull requests classify changed paths and run the applicable Go, Rust, Admin UI,
installer and native Docker checks in parallel. Unknown paths or unavailable
history select full CI. Documentation-only changes do not build application
images. Known repository metadata and the readiness caller are excluded from
automatic release triggers and latest freshness checks. Test-only changes remain
release inputs because they can repair a failed publication; PRs still select
only applicable checks. Browser assets use AMD64 integration
checks; Go/Rust native changes,
npm build-tool changes and Docker/Compose changes retain both architectures.
Test-only Go changes run Go checks. Go and Rust source suites do not trigger
one another; native image checks retain runtime integration coverage. The
classifier uses the actual PR merge commit's first parent and has regression tests.

PR source checks run in parallel. Native Docker AMD64 and ARM64 jobs start
only after all applicable source checks succeed; failed source checks skip
both image builds. Native architectures still run in parallel with each other.
Across PRs, heavy Docker builds use two stable PR-number lanes per architecture,
each with one active job and a queue of up to 100 pending jobs. Even PR numbers
use the original build group and odd numbers use a second group. Lanes are
independent, not a work-stealing pool, so an idle lane does not drain another
lane's queue. This preserves slots for short checks; different PRs do not
supersede one another while queue capacity remains. Workflow-level cancellation still removes obsolete runs of the same
PR. No-op checks and manual validation bypass the PR Docker queues. Release
builds use their own latest-wins workflow group. This trades individual PR
Docker latency for shared CI responsiveness; if a queue fills, GitHub cancels
additional arrivals and those PR checks need a fresh run.

CI gate is the only required status check. It verifies classification and each
applicable job, including explicit platform no-ops. Individual job names remain
available for diagnostics.

Automatic main pushes (except known metadata and the readiness caller) first
pass the release-debounce environment. Configure its **Wait timer to 3 minutes**
in repository Settings > Environments; the timer is repository configuration,
not YAML. No secrets, reviewers or custom protection rules are needed.
The wait does not allocate a runner; `deployment: false` avoids deployment
records. If the environment has not been configured, there is no actual delay.
PR checks and manual dispatch bypass this gate. Node.js is pinned by
`.node-version` and the matching Docker image; Renovate maintains the latest
compatible release. A newer release cancels the
previous waiting/running release through the existing concurrency group.
Main releases retain full source checks on the merged commit, then build and test
each native image by digest in both reverse-proxy and standalone modes before promoting
the multi-platform manifest. Latest wins: a newer release run cancels the
previous running/pending release, including compilation and publication steps.
The previous tested latest remains available until a verified multi-platform
manifest replaces it. Intermediate commits need not receive SHA tags. After
source checks, a freshness guard skips superseded native builds; metadata-only
commits do not trigger a replacement release. Freshness is checked again before
latest promotion. Cancellation can leave staged digests or a verified SHA tag
without latest promotion; continuous merges can delay releases and interrupt
cache exports. To retry, dispatch Build on main with publish=true, not an old
run's re-run button. Manual dispatch defaults to validation without publication;
publication is rejected outside main. Scheduled CI is disabled.

Host Go checks use an independent `go-ci-v1` cache for module downloads and
compiler artifacts, with actual toolchain/runner image identity, workspace
dependency hashes and fallback restore keys. Only successful Go checks write
this cache; Admin UI uses setup-go without its built-in cache. The manifest
validates both restored trees, and a new generation repairs partial caches or
adds newly downloaded modules. Exact valid hits with no new modules avoid
re-uploading. This cache is separate from the Alpine Docker caches.
Rust uses cargo fmt, cargo clippy and cargo test (including the separate
hbb_common WebRTC suite). Both server/target and libs/hbb_common/target are
cached by rust-cache;
workspace crates are not intentionally reused. Admin UI uses the npm download
cache. Docker reads the existing per-platform registry layer cache;
PRs read caches but do not export full intermediate layers; main alone updates
the registry cache. In #273 the ARM64 cache upload took 253 seconds after the
image was built. Rust Docker dependencies use a cargo-chef recipe plus the external hbb_common
manifest; real local crates and generated protobuf/version sources are rebuilt.
Go Docker caches are keyed by architecture, Go build instructions, module
manifests, Go version and the complete installed apk package inventory. They
are restored into BuildKit mounts by buildkit-cache-dance. Cold exports use the
BuildKit tar exporter, unpack with runner ownership and writable directories,
and validate both mounts before saving. A partial or failed export is not saved. Cold or incomplete
caches receive a fresh build seed, and only populated mounts are exported and
saved after the image tests. Warm hits reuse the seed and skip cache upload.
PR caches are scoped to the PR merge ref; the first main run seeds main caches.
The AMD64 browser test uses Chrome and nginx already installed on the hosted
runner, logs the browser version, and caches Python package downloads. Local
browser tests still default to Playwright's bundled Chromium; CI pins Playwright
but follows the hosted runner's Chrome version. No browser/CDN or apt download
is needed in CI.
Docker excludes Go unit tests, Admin UI tests and known non-build files from
its context. Vite copies its explicit config, public assets and source.
Cache hits are not a substitute for tests. Compare cold and warm
runs before estimating performance gains. The SQLx CLI is cached independently
from the Rust build; the first run in a cache scope may install it.

## Before Submitting

- Check `git status`, review the full diff, and make sure only intended files are included.
- Run the narrowest relevant tests/checks from repository evidence.
- If tests cannot run, report the exact command and exact error.

## Code Style

- Keep changes focused; prefer clear, simple code over clever code; avoid unrelated refactors.
- Do not silently change behavior outside the task scope; reuse existing project style and architecture.
- Do not introduce new dependencies, frameworks, tooling, generated files, or large artifacts unless the change explicitly requires it.
- Do not commit secrets, tokens, credentials, local-only config, logs, cache files, benchmark outputs, or generated runtime artifacts unless explicitly required.

## Commit Messages

Convention: `scope: short imperative summary` — English only, lowercase scope, short
imperative summary, no trailing period, one logical change per commit. Observed scopes:
`admin-ui`, `api`, `server`, `docker`, `workflow`, `docs`, `chore` (7), `fix` (3).

## Pull Requests

PR titles follow the same scoped template as commit messages (`<scope>: <imperative summary>`),
e.g. `admin-ui: remove remaining legacy table and dialog remnants`,
`docker: build admin-ui inside production image`, `workflow: switch packer to single-binary output`.
The PR body should include, at minimum:

- summary
- why/context
- validation/tests run
- screenshots or manual verification steps for UI changes, when relevant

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

Project structure changes over time: AGENTS.md and CONTRIBUTING.md are guidance, not a
replacement for checking the actual tree. When structure, commands, architecture, test
flow, contribution rules, release flow, or entry points change, update the relevant
Markdown file in the same PR; keep updates small and do not duplicate the full file tree.

## Releases

Every release must include meaningful release notes:

- Before publishing, check previous notes and review changes since the previous tag; use actual commits, merged PRs, linked issues, and final code changes.
- Do not invent features, fixes, impact, or breaking changes; call out user-visible, breaking, migration, compatibility, security, benchmark/default, and data-format changes when relevant.
- If a release is created automatically by GitHub Actions, its body must still be reviewed and updated before completion: a GitHub Release with an empty, placeholder, too-thin, or unreviewed auto-generated-only body is considered unfinished even if the tag and assets were created successfully.
- Before marking release work as done, verify the GitHub Release page contains the correct tag, title, body, and assets.

<!-- carry-forward: bashrusakh/DeskForge@9017b71340563bced7ea6571f271087ceb4d692c; section: License & attribution (AGPL-3.0) -->
## License & attribution (AGPL-3.0)

See [LICENSE](LICENSE) and [NOTICE](NOTICE). The covered DeskForge distribution is
identified as **AGPL-3.0** because `server/` is AGPL-3.0 and is the strongest copyleft in
the covered bundle — this does not relicense separate or independent components, and the
inventory is incomplete with no signatures, attestations, or full-sovereignty claim
(canonical wording: [README.md](README.md) "License"). When you add new files derived from
upstream sources:

- **Keep** the upstream copyright header at the top of the file.
- **Append** your modification line below it, don't replace.
- New original files: standard AGPL header is fine; add yours.

See [NOTICE](NOTICE) for the recorded bundled components and their copyrights.

<!-- carry-forward: bashrusakh/DeskForge@9017b71340563bced7ea6571f271087ceb4d692c; section: Local development -->
## Local development

Tracked `.gitattributes` files currently apply under `api/` and
`api/resources/web/js/`; there is no repository-root `.gitattributes`. To run
the server stack, see "Dev Commands" above.
