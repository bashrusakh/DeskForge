# DeskForge — agent reference

DeskForge is a self-hosted RustDesk-compatible server with a Go API, Vue admin panel
and custom client builder. The production image runs hbbs, hbbr and the API under s6.

## Where to work

| Area | Path |
| --- | --- |
| Rust ID/relay server | `server/` |
| Go API, controllers, services and models | `api/` |
| Vue 3 / Element Plus admin UI | `admin-ui/` |
| Browser client and protocol | `web-client-ui/`, `api/resources/web/js/` |
| Docker deployment | `compose.yaml`, `install.sh`, `docker/` |
| Shared Rust library (tracked copy) | `libs/hbb_common/` |
| Client build workflows | Configured RustDesk client fork, not DeskForge |

The API serves the compiled admin UI at `/admin/` and the optional web client at
`/webclient/`. `/api/` serves the native client; `/api/admin/` includes public,
authenticated-user and privileged admin routes. Check each route's actual middleware.
Go and Rust share the JWT contract and server public key file.

`github-build/` contains documentation only; client-build artifacts and update payloads live in the configured artifact store (local `rdgen-data` by default or S3; see [Artifact storage](docs/DEPLOYMENT.md#artifact-storage)).

## Working rules

- Read and follow [PROJECT_RULES.md](rules/PROJECT_RULES.md) for all work (mandatory).
- Read and follow [CONFIGURATION_RULES.md](rules/CONFIGURATION_RULES.md) for all configuration and settings interface work (mandatory).
- Read and follow [UI_RULES.md](rules/UI_RULES.md) for all changes affecting user interfaces, including backend-driven changes (mandatory).
- Read and follow [UI_COMPONENT_RULES.md](rules/UI_COMPONENT_RULES.md) for all changes affecting Admin UI components (mandatory).
- Read [CONTRIBUTING.md](CONTRIBUTING.md) for development commands and contribution rules.
- Read [Deployment](docs/DEPLOYMENT.md) for environment and runtime behavior.
- Read [Architecture](docs/ARCHITECTURE.md), [Database support](docs/DATABASE-SUPPORT.md),
  and the [Licensing](docs/LICENSING-ACCEPTANCE.md) and
  [WebRTC](docs/WEBRTC-ACCEPTANCE.md) acceptance records when working in those areas.
- Read [Client Builder](github-build/README.md) for the active build flow;
  [API README](api/README.md) for its API/security contract;
  [API client](packages/api-client/README.md) for generated typed clients.
- Read [Maintaining the forks](docs/FORKS-AND-PINS.md) and
  [the library patch record](libs/hbb_common/UPSTREAM.md) before changing fork or pin behavior.
- Follow the [browser protocol update policy](docs/FORKS-AND-PINS.md#updating-the-browser-protocol)
  when changing the supported native release or browser protocol.
- Preserve the existing architecture and scope; do not modify upstream repositories.
- Keep secrets out of logs, commits and API responses.
- Keep Go controllers, services and models separate. Prefer typed values and errors; avoid `interface{}` and raw SQL bypasses (migration/repair SQL is an exception). Run `go vet` and `errcheck` when available.
- Keep Rust clippy-clean; use `?` instead of production `unwrap()`.
- Use Vue Composition API, Pinia and Element Plus.
- Check native client and admin UI compatibility when changing API routes.
- When controllers or Swagger annotations change, regenerate the OpenAPI documents
  (`cd api && go run ./cmd/openapigen`) and typed clients
  (`cd packages/api-client && bun install --frozen-lockfile --ignore-scripts && bun run generate`),
  then verify with `bun run check` in `packages/api-client`; see the
  [API README](api/README.md#interactive-api-documentation) and
  [API client README](packages/api-client/README.md#regeneration).
- Check migrations on supported database engines when changing schema; report untested engines.
- Check Go/Rust token compatibility when changing JWT; run the UI build for UI changes.
- For Docker changes, verify supervised services start and become healthy.
- For configuration changes, update `.env.example` and relevant deployment docs.
- Use current source, tests and actual GitHub state to verify a finding before opening an issue.
