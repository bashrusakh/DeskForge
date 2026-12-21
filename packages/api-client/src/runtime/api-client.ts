// The ONE app-owned runtime for both API surfaces.
// Transport, base URL, auth headers, 401/403 policy and envelope handling live
// here; the generated schemas under src/admin and src/native stay type-only.

import createClient, { type Client, type Middleware } from "openapi-fetch";
import type { paths as AdminPaths } from "../admin/api-schema";
import type { paths as NativePaths } from "../native/api-schema";

export type FetchLike = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>;

/** The `{ code, message, data }` envelope every DeskForge JSON response uses. */
export type Envelope<T = unknown> = { code: number; message?: string; data?: T };

/**
 * Rejection shape for a non-zero envelope code. Mirrors what the Admin UI
 * axios interceptor attached: the envelope fields are merged onto the Error,
 * plus the HTTP status and the original envelope under `response.data`.
 */
export type ApiEnvelopeError = Error &
  Envelope & {
    response: { status: number; data: unknown };
    interceptorHandled: true;
  };

export type TokenGetter = () => string | undefined;

export type ApiClientOptions = {
  /** API origin, e.g. `/api` or `https://deskforge.example/api`. */
  baseUrl: string;
  /** Fetch implementation; injectable for tests and non-browser runtimes. */
  fetch?: FetchLike;
  /** Cookie policy forwarded to every request. */
  credentials?: RequestCredentials;
  /** Returns headers to merge into each request; omit for unauthenticated clients. */
  authHeaders?: () => Record<string, string> | undefined;
  /** Policy hook for HTTP 401/403 responses. Default: no-op. */
  onUnauthorized?: (response: Response) => void | Promise<void>;
  /** Observes envelope rejections before they are thrown. */
  onError?: (error: ApiEnvelopeError, response: Response) => void;
};

export type AppClientOptions = Omit<ApiClientOptions, "authHeaders"> & {
  /** Read at request time so login/logout take effect without rebuilding the client. */
  getToken?: TokenGetter;
};

const authMiddleware = (getAuthHeaders: () => Record<string, string> | undefined): Middleware => ({
  onRequest({ request }) {
    const headers = getAuthHeaders();
    if (!headers) return;
    for (const [name, value] of Object.entries(headers)) request.headers.set(name, value);
  },
});

const isEnvelope = (value: unknown): value is Envelope =>
  typeof value === "object" && value !== null && typeof (value as { code?: unknown }).code === "number";

const envelopeMiddleware = (hooks: Pick<ApiClientOptions, "onUnauthorized" | "onError">): Middleware => ({
  async onResponse({ response }) {
    if (response.status === 401 || response.status === 403) await hooks.onUnauthorized?.(response);

    const contentType = response.headers.get("content-type") ?? "";
    // Binary downloads have no JSON envelope; leave their body untouched.
    if (!contentType.includes("json")) return;

    let envelope: unknown;
    try {
      envelope = await response.clone().json();
    } catch {
      return;
    }
    if (!isEnvelope(envelope) || envelope.code === 0) return;

    const error = Object.assign(new Error(envelope.message || response.statusText), envelope, {
      response: { status: response.status, data: envelope },
      interceptorHandled: true as const,
    }) as ApiEnvelopeError;
    hooks.onError?.(error, response);
    throw error;
  },
});

/** Build a typed client with the DeskForge auth/envelope middleware stack. */
export const createApiClient = <Paths extends {}>(options: ApiClientOptions): Client<Paths> => {
  const client = createClient<Paths>({
    baseUrl: options.baseUrl,
    fetch: options.fetch,
    credentials: options.credentials,
  });
  client.use(authMiddleware(options.authHeaders ?? (() => undefined)));
  client.use(envelopeMiddleware(options));
  return client;
};

/** Admin API client: sends the `api-token` header. */
export const adminClient = ({ getToken, ...options }: AppClientOptions): Client<AdminPaths> =>
  createApiClient<AdminPaths>({
    ...options,
    authHeaders: () => {
      const token = getToken?.();
      return token ? { "api-token": token } : undefined;
    },
  });

/** Native API client: sends `Authorization: Bearer <token>`. */
export const nativeClient = ({ getToken, ...options }: AppClientOptions): Client<NativePaths> =>
  createApiClient<NativePaths>({
    ...options,
    authHeaders: () => {
      const token = getToken?.();
      return token ? { Authorization: `Bearer ${token}` } : undefined;
    },
  });
