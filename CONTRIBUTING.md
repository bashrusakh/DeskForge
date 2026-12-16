# Contributing to DeskForge

## Project Context

Repository: `bashrusakh/DeskForge` — default branch: `main`.
Follow [PROJECT_RULES.md](PROJECT_RULES.md). See [README.md](README.md) for the product overview and [GitHub Issues](https://github.com/bashrusakh/DeskForge/issues) for open work.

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

PR checks select applicable source and platform jobs by changed paths; unknown
paths or history select full CI. Documentation-only changes skip image builds.
Native image jobs follow successful source checks. The `CI gate` verifies all
applicable jobs and is the required check. The authoritative job selection,
concurrency and cache configuration is in [Build workflow](.github/workflows/build.yml).

- Obsolete runs for the same PR are cancelled; different PRs use bounded build
  queues. If a queue overflows, rerun the affected PR checks.
- Main releases run source checks, then build and test each native image by digest
  in both external-proxy and standalone modes before publishing the manifest.
  Newer releases supersede older ones; the previous tested `latest` remains
  available until promotion succeeds.
- Maintain a 3-minute wait timer on the `release-debounce` GitHub environment.
  Manual validation bypasses the timer. To retry publication, dispatch Build on
  main with `publish=true`; default manual dispatch validates without publishing.
- PRs consume registry layer caches; main updates them. Cache keys and export
  checks are owned by the workflow and build scripts. Compare cold and warm runs
  before claiming performance improvements.
- Configure GHCR package visibility for the intended audience; verify anonymous
  pulls when publishing publicly. GitHub does not allow making a public package private again.

For local Rust build metadata, set `SOURCE_DATE_EPOCH`; otherwise active builds
use `unknown`. CI uses a stable image epoch and passes `RUST_BUILD_EPOCH` to
the final Rust build. Wall-clock metadata is opt-in via
`RUSTDESK_NON_REPRODUCIBLE_DEBUG=1`.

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
imperative summary, no trailing period, one logical change per commit. Example scopes:
`admin-ui`, `api`, `server`, `docker`, `workflow`, `docs`, `chore`, `fix`.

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

Follow [PROJECT_RULES.md](PROJECT_RULES.md) and the documentation map above.
Verify changed links, commands and claims against the implementation.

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
recorded inventory is incomplete. See the [README license section](README.md#license). When adding files derived from upstream sources:

- **Keep** the upstream copyright header at the top of the file.
- **Append** your modification line below it, don't replace.
- New original files: standard AGPL header is fine; add yours.

See [NOTICE](NOTICE) for the recorded bundled components and their copyrights.
