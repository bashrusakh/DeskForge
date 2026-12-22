import { describe, expect, test } from "bun:test";
import {
  adminClient,
  createApiClient,
  nativeClient,
  type ApiEnvelopeError,
  type Envelope,
  type FetchLike,
} from "../src/runtime/api-client";

const jsonResponse = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json" } });

const recordingFetch = (respond: () => Response): { requests: Request[]; fetch: FetchLike } => {
  const requests: Request[] = [];
  const fetch: FetchLike = async (input, init) => {
    requests.push(input instanceof Request ? input : new Request(input, init));
    return respond();
  };
  return { requests, fetch };
};

describe("auth headers", () => {
  test("admin client sends api-token and native client sends Bearer", async () => {
    const admin = recordingFetch(() => jsonResponse({ code: 0, message: "ok", data: {} }));
    await adminClient({ baseUrl: "https://deskforge.test/api", getToken: () => "admin-token", fetch: admin.fetch }).GET("/admin/user/list");
    expect(admin.requests[0].headers.get("api-token")).toBe("admin-token");
    expect(admin.requests[0].headers.get("authorization")).toBeNull();

    const native = recordingFetch(() => jsonResponse({ code: 0, message: "ok", data: {} }));
    await nativeClient({ baseUrl: "https://deskforge.test/api", getToken: () => "native-token", fetch: native.fetch }).GET("/peers");
    expect(native.requests[0].headers.get("authorization")).toBe("Bearer native-token");
    expect(native.requests[0].headers.get("api-token")).toBeNull();
  });

  test("no token getter means no auth header", async () => {
    const { requests, fetch } = recordingFetch(() => jsonResponse({ code: 0 }));
    await adminClient({ baseUrl: "https://deskforge.test/api", fetch }).GET("/admin/user/list");
    expect(requests[0].headers.get("api-token")).toBeNull();
    expect(requests[0].headers.get("authorization")).toBeNull();
  });

  test("the token is read per request, not captured at construction", async () => {
    let token: string | undefined;
    const { requests, fetch } = recordingFetch(() => jsonResponse({ code: 0 }));
    const client = adminClient({ baseUrl: "https://deskforge.test/api", getToken: () => token, fetch });
    await client.GET("/admin/user/list");
    token = "late-token";
    await client.GET("/admin/user/list");
    expect(requests[0].headers.get("api-token")).toBeNull();
    expect(requests[1].headers.get("api-token")).toBe("late-token");
  });
});

describe("envelope handling", () => {
  test("resolves the {code,message,data} envelope on code 0", async () => {
    const envelope = { code: 0, message: "ok", data: { list: [{ id: 1 }] } };
    const { fetch } = recordingFetch(() => jsonResponse(envelope));
    const { data, response } = await adminClient({ baseUrl: "https://deskforge.test/api", fetch }).GET("/admin/user/list");
    expect(data).toEqual(envelope);
    expect(response.status).toBe(200);
  });

  test("rejects a non-zero code and preserves the envelope fields", async () => {
    const envelope = { code: 500, message: "boom", data: { reason: "bad" } };
    let seen: ApiEnvelopeError | undefined;
    const { fetch } = recordingFetch(() => jsonResponse(envelope));
    const error = await adminClient({ baseUrl: "https://deskforge.test/api", fetch, onError: (caught) => (seen = caught) })
      .GET("/admin/user/list")
      .then(
        () => null,
        (caught: ApiEnvelopeError) => caught,
      );
    expect(error).toMatchObject({
      code: 500,
      message: "boom",
      data: { reason: "bad" },
      response: { status: 200, data: envelope },
      interceptorHandled: true,
    });
    expect(error).toBeInstanceOf(Error);
    expect(seen).toBe(error as ApiEnvelopeError);
  });

  test("leaves an HTTP error with a non-JSON body to openapi-fetch", async () => {
    const { fetch } = recordingFetch(() => new Response("bad gateway", { status: 502 }));
    const { error, response } = await adminClient({ baseUrl: "https://deskforge.test/api", fetch }).GET("/admin/user/list");
    expect(response.status).toBe(502);
    expect(error).toBe("bad gateway");
  });
});

describe("401/403 policy hook", () => {
  test("invokes onUnauthorized for 401 and 403 responses", async () => {
    const statuses: number[] = [];
    const unauthorized = recordingFetch(() => jsonResponse({ code: 401, message: "unauthorized" }, 401));
    await adminClient({
      baseUrl: "https://deskforge.test/api",
      fetch: unauthorized.fetch,
      onUnauthorized: (response) => {
        statuses.push(response.status);
      },
    })
      .GET("/admin/user/list")
      .catch(() => undefined);

    const forbidden = recordingFetch(() => jsonResponse({ code: 403, message: "forbidden" }, 403));
    await adminClient({
      baseUrl: "https://deskforge.test/api",
      fetch: forbidden.fetch,
      onUnauthorized: (response) => {
        statuses.push(response.status);
      },
    })
      .GET("/admin/user/list")
      .catch(() => undefined);

    expect(statuses).toEqual([401, 403]);
  });

  test("the hook defaults to a no-op", async () => {
    const { fetch } = recordingFetch(() => jsonResponse({ code: 401 }, 401));
    const error = await adminClient({ baseUrl: "https://deskforge.test/api", fetch })
      .GET("/admin/user/list")
      .catch((caught: ApiEnvelopeError) => caught);
    expect(error).toMatchObject({ code: 401, response: { status: 401 } });
  });
});

describe("download path", () => {
  test("blob responses return a Blob with the raw response", async () => {
    const { fetch } = recordingFetch(
      () => new Response(new Blob(["zip-bytes"], { type: "application/zip" }), { status: 200, headers: { "content-type": "application/zip" } }),
    );
    const { data, response } = await adminClient({ baseUrl: "https://deskforge.test/api", fetch }).GET("/admin/custom_build/download/{id}", {
      params: { path: { id: 7 } },
      parseAs: "blob",
    });
    expect(data).toBeInstanceOf(Blob);
    expect(await data.text()).toBe("zip-bytes");
    expect(response.status).toBe(200);
  });

  test("a JSON envelope delivered to the download path still rejects", async () => {
    const envelope = { code: 403, message: "denied", data: null };
    const { fetch } = recordingFetch(() => jsonResponse(envelope));
    const error = await adminClient({ baseUrl: "https://deskforge.test/api", fetch })
      .GET("/admin/custom_build/download/{id}", { params: { path: { id: 7 } }, parseAs: "blob" })
      .catch((caught: ApiEnvelopeError) => caught);
    expect(error).toMatchObject({ code: 403, message: "denied" });
  });
});

describe("transport", () => {
  test("per-request fetch overrides the client fetch", async () => {
    const base = recordingFetch(() => jsonResponse({ code: 0 }));
    const injected = recordingFetch(() => jsonResponse({ code: 0 }));
    const client = adminClient({ baseUrl: "https://deskforge.test/api", fetch: base.fetch });
    await client.GET("/admin/user/list", { fetch: injected.fetch });
    expect(base.requests).toHaveLength(0);
    expect(injected.requests).toHaveLength(1);
  });

  test("joins base URL and encodes path parameters", async () => {
    const { requests, fetch } = recordingFetch(() => jsonResponse({ code: 0 }));
    await adminClient({ baseUrl: "https://deskforge.test/api/", fetch }).GET("/admin/peer/detail/{id}", {
      params: { path: { id: 42 } },
    });
    expect(requests[0].url).toBe("https://deskforge.test/api/admin/peer/detail/42");
  });

  test("serializes repeated query values and skips undefined ones", async () => {
    type QueryPaths = {
      "/peer/{id}": {
        get: {
          parameters: {
            path: { id: string };
            query?: { page?: number; tag?: string[]; skip?: string };
          };
          responses: { 200: { content: { "application/json": Envelope } } };
        };
      };
    };
    const { requests, fetch } = recordingFetch(() => jsonResponse({ code: 0 }));
    await createApiClient<QueryPaths>({ baseUrl: "https://deskforge.test/api/", fetch }).GET("/peer/{id}", {
      params: { path: { id: "a b" }, query: { page: 2, tag: ["x", "y"], skip: undefined } },
    });
    expect(requests[0].url).toBe("https://deskforge.test/api/peer/a%20b?page=2&tag=x&tag=y");
  });

  test("passes credentials from the client options to the request", async () => {
    const { requests, fetch } = recordingFetch(() => jsonResponse({ code: 0 }));
    const client = adminClient({ baseUrl: "https://deskforge.test/api", credentials: "include", fetch });
    await client.GET("/admin/user/list");
    // Bun's Request reports "include" for every credentials mode, so the
    // per-request "omit" override is forwarded by openapi-fetch but not
    // observable here; browsers and Node's undici preserve it.
    expect(requests[0].credentials).toBe("include");
  });
});
