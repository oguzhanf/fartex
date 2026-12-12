import { describe, expect, it, vi } from "vitest";
import { ApiError, createApi } from "./api";

type Call = { url: string; init: RequestInit };

function setup(status: number, body?: unknown) {
  const calls: Call[] = [];
  const fetchFn = (async (url: string, init: RequestInit = {}) => {
    calls.push({ url, init });
    return new Response(body === undefined ? null : JSON.stringify(body), {
      status,
      headers: body === undefined ? {} : { "Content-Type": "application/json" },
    });
  }) as unknown as typeof fetch;
  const onUnauthorized = vi.fn();
  return { calls, api: createApi({ fetchFn, onUnauthorized }), onUnauthorized };
}

const header = (c: Call, name: string) =>
  (c.init.headers as Record<string, string>)[name];

describe("api request headers", () => {
  it("adds X-Fartex-Request to a POST", async () => {
    const { api, calls } = setup(201, { id: "1", ref: "C-0001" });
    await api.createCase("Phishing");
    expect(calls[0].url).toBe("/api/v1/cases");
    expect(calls[0].init.method).toBe("POST");
    expect(header(calls[0], "X-Fartex-Request")).toBe("1");
    expect(calls[0].init.body).toBe(JSON.stringify({ title: "Phishing" }));
  });

  it("adds X-Fartex-Request to logout and login", async () => {
    const a = setup(204);
    await a.api.logout();
    expect(header(a.calls[0], "X-Fartex-Request")).toBe("1");
    const b = setup(204);
    await b.api.login("tok");
    expect(header(b.calls[0], "X-Fartex-Request")).toBe("1");
    expect(b.calls[0].url).toBe("/api/v1/session/login");
  });

  it("does not add it to a GET", async () => {
    const { api, calls } = setup(200, { items: [] });
    await api.listCases();
    expect(header(calls[0], "X-Fartex-Request")).toBeUndefined();
    expect(calls[0].init.method ?? "GET").toBe("GET");
  });

  it("returns the items of a list", async () => {
    const { api } = setup(200, { items: [{ id: "a" }] });
    expect(await api.listCases()).toEqual([{ id: "a" }]);
  });
});

describe("api 401 handling", () => {
  it("calls onUnauthorized and throws on a 401", async () => {
    const { api, onUnauthorized } = setup(401, { error: "unauthorized" });
    await expect(api.listCases()).rejects.toBeInstanceOf(ApiError);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });

  it("does not redirect when the sign-in link is refused, and keeps the server message", async () => {
    const msg =
      "This sign-in link has expired or was already used. Run: fartex login-link";
    const { api, onUnauthorized } = setup(401, {
      error: "link_invalid",
      message: msg,
    });
    const err = await api.login("old").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect((err as ApiError).message).toBe(msg);
    expect((err as ApiError).code).toBe("link_invalid");
    expect(onUnauthorized).not.toHaveBeenCalled();
  });

  it("reports a 401 from the session check without throwing noise twice", async () => {
    const { api, onUnauthorized } = setup(401, { error: "unauthorized" });
    await expect(api.getSession()).rejects.toBeInstanceOf(ApiError);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });
});

describe("api errors", () => {
  it("turns a network failure into an ApiError with status 0", async () => {
    const fetchFn = (async () => {
      throw new TypeError("failed");
    }) as unknown as typeof fetch;
    const api = createApi({ fetchFn, onUnauthorized: () => {} });
    const err = await api.listCases().catch((e: unknown) => e);
    expect((err as ApiError).status).toBe(0);
    expect((err as ApiError).message).toMatch(/Cannot reach the server/);
  });

  it("uses a plain fallback message when the body is not JSON", async () => {
    const { api } = setup(500);
    const err = await api.listCases().catch((e: unknown) => e);
    expect((err as ApiError).status).toBe(500);
    expect((err as ApiError).message.length).toBeGreaterThan(10);
  });

  it("builds the content link from the evidence id", () => {
    const { api } = setup(200);
    expect(api.contentUrl("a/b")).toBe("/api/v1/evidence/a%2Fb/content");
  });
});
