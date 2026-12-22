# @deskforge/api-client

Generated TypeScript schemas for both DeskForge API surfaces plus one small
runtime client consumed by the web client. The Admin UI adopts the same client
in the stacked PR #627.

## Ownership

- **Go API (`api/`)** owns the HTTP contract. The OpenAPI documents at
  `api/docs/admin/admin_openapi.json` and `api/docs/api/api_openapi.json` are
  generated from handler annotations with `api/cmd/openapigen`; see
  [api/README.md](../../api/README.md).
- **This package** owns the checked-in copies of those documents as TypeScript
  types (`src/admin/api-schema.d.ts`, `src/native/api-schema.d.ts`) and the
  transport policy in `src/runtime/api-client.ts`.
- **Applications** own presentation and state. They import schema types and the
  runtime instead of re-declaring request/response shapes or a second
  transport.

```
src/
  admin/api-schema.d.ts    generated from api/docs/admin/admin_openapi.json
  native/api-schema.d.ts   generated from api/docs/api/api_openapi.json
  runtime/api-client.ts    openapi-fetch factory, middleware, admin/native helpers
test/api-client.test.ts    runtime behavior
```

Only `src/runtime` and `test` are hand-written. Never edit the `api-schema.d.ts`
files; regenerate them.

## Regeneration

The specs must be current first (from `api/`: `go run ./cmd/openapigen`, see the
API README). Then, from this directory:

```bash
bun install --frozen-lockfile --ignore-scripts
bun run generate   # rewrite both api-schema.d.ts files
bun run check      # CI drift check: fails if checked-in types are stale
bun run typecheck  # tsc --noEmit over src
bun test
```

`check` runs openapi-typescript with `--check`, which regenerates in memory and
compares against the checked-in file without writing it. The generation is
deterministic (no timestamps or absolute paths), so a stale copy is the only
reason for drift.

## Runtime

```ts
import { adminClient } from "./src/runtime/api-client";

const client = adminClient({
  baseUrl: "/api",
  getToken: () => token, // read per request; undefined sends no header
  credentials: "include",
  onUnauthorized: (response) => logout(), // 401/403 policy, default no-op
});

const { data, error, response } = await client.GET("/admin/user/list", {
  params: { query: { page: 1 } },
});
```

- `adminClient` sends `api-token: <token>`; `nativeClient` sends
  `Authorization: Bearer <token>`. There is no URL or per-operation security
  guessing: each app builds the client for its surface.
- `createApiClient<Paths>(options)` is the generic factory when another surface
  or a custom auth scheme is needed.
- Results use openapi-fetch's native `{ data, error, response }` shape: a
  non-2xx response resolves with `error` and `response` instead of throwing,
  and per-call options (`fetch`, `baseUrl`, `credentials`, `parseAs`,
  `middleware`) behave as documented by openapi-fetch 0.17.0.
- A successful `{ code, message, data }` envelope is returned unchanged as
  `data`.
- A JSON envelope with `code !== 0` **rejects** with an `ApiEnvelopeError`: the
  envelope's `code`, `message` and `data` are merged onto the `Error`, together
  with `response: { status, data }` and `interceptorHandled: true` (the shape the
  Admin UI axios interceptor used to attach).
- Extension points: every returned client is an openapi-fetch `Client`, so
  `client.use(myMiddleware)` adds policy (e.g. `Accept-Language`, cache
  headers), and a request can pass a one-off `middleware` array. Middleware runs
  in registration order for requests and reverse order for responses.

### Downloads

Binary endpoints (`/admin/custom_build/download/{id}` and public downloads)
must be called with `parseAs: "blob"`:

```ts
const { data } = await client.GET("/admin/custom_build/download/{id}", {
  params: { path: { id } },
  parseAs: "blob",
});
```

The envelope middleware parses only JSON content types, so a download body is
never consumed. A failure that still arrives as a JSON envelope with HTTP 200 is
rejected instead of being saved as a zip.

## How applications consume it

The web client consumes it through path aliases
(`@deskforge/api-client/*` → `packages/api-client/src/*`) configured in
`web-client-ui/vite.config.ts` and the `tsconfig.json` files of `web-client-ui`
and `api/resources/web/js`. The Admin UI alias (`admin-ui/vite.config.js`,
`admin-ui/jsconfig.json`) ships in the stacked PR #627. Because the package is
private, has no build step (TS source plus `.d.ts` schemas) and declares no
exports map, the consuming bundler compiles the aliased source directly:

```ts
import { nativeClient } from "@deskforge/api-client/runtime/api-client";
import type { paths } from "@deskforge/api-client/native/api-schema";
```

Keep one client instance per app and surface, and reuse the generated schema
types (`paths`, `components["schemas"][...]`) for request/response typing.
OpenAPI components are emitted per document, so there is intentionally no
hand-maintained shared type tree; a type needed by both surfaces comes from the
document that owns it, or is derived from both at the consumer.

## Known caveats

- Envelope rejection requires a JSON content type. A JSON error body served
  with a binary/non-JSON content type, or a binary error body, is not parsed;
  inspect `response.status`/`content-type` for those.
- Non-2xx non-JSON responses resolve to openapi-fetch's `{ error, response }`
  instead of rejecting; inspect `error` or `response.status` at the call site.
- Relative `baseUrl` values (e.g. `/api`) work in browsers. Bun and Node build a
  `Request` object internally, which requires an absolute URL, so non-browser
  tests and runtimes need an absolute base URL.
- `openapi-typescript` declares a `typescript@^5.x` peer, so this package pins
  TypeScript 5.9.3 rather than the newer 7.x line.
- Bun's `Request` implementation reports `credentials: "include"` for every
  value, so the browser/Node credentials semantics are exercised only outside
  the bun test runner.
