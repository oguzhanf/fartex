import { describe, expect, it, vi } from "vitest";
import { ApiError, createApi } from "./api";
import { redeemToken, signOut } from "./session";

describe("signOut", () => {
  it("signs out when the server says so", async () => {
    const logout = vi.fn().mockResolvedValue(undefined);
    expect(await signOut(logout)).toEqual({ signedOut: true });
    expect(logout).toHaveBeenCalledTimes(1);
  });

  it("says so, and keeps the signed-in state, when the server cannot be reached", async () => {
    const logout = vi
      .fn()
      .mockRejectedValue(new ApiError(0, "network", "Cannot reach the server. Check that fartex is running, then try again."));
    const result = await signOut(logout);
    expect(result.signedOut).toBe(false);
    if (result.signedOut) throw new Error("unreachable");
    expect(result.message).toMatch(/Sign-out failed/);
    expect(result.message).toMatch(/still signed in/);
    expect(result.message).toContain("Cannot reach the server");
  });

  it("says so on a server error", async () => {
    const result = await signOut(() => Promise.reject(new ApiError(500, "internal", "Sign-out failed. Try again.")));
    expect(result.signedOut).toBe(false);
  });

  it("says so on an error that is not an API error", async () => {
    const result = await signOut(() => Promise.reject(new Error("boom")));
    expect(result.signedOut).toBe(false);
    if (result.signedOut) throw new Error("unreachable");
    expect(result.message).toMatch(/still signed in/);
  });

  it("treats a 401 as signed out: the session had already ended", async () => {
    const result = await signOut(() => Promise.reject(new ApiError(401, "unauthorized", "Sign in is required.")));
    expect(result).toEqual({ signedOut: true });
  });

  it("works through the real client: a failed POST keeps the state, a 204 clears it", async () => {
    const fail = createApi({
      fetchFn: (async () => new Response(JSON.stringify({ error: "internal", message: "Sign-out failed. Try again." }), { status: 500 })) as unknown as typeof fetch,
      onUnauthorized: () => {},
    });
    expect((await signOut(() => fail.logout())).signedOut).toBe(false);
    const ok = createApi({
      fetchFn: (async () => new Response(null, { status: 204 })) as unknown as typeof fetch,
      onUnauthorized: () => {},
    });
    expect((await signOut(() => ok.logout())).signedOut).toBe(true);
  });
});

describe("redeemToken", () => {
  it("removes the token from the address before the request is sent", async () => {
    const address = { hash: "#token=SECRETTOKEN" };
    const seen: { hashAtSend: string; body: string }[] = [];
    const api = createApi({
      fetchFn: (async (_url: string, init: RequestInit) => {
        seen.push({ hashAtSend: address.hash, body: String(init.body) });
        return new Response(null, { status: 204 });
      }) as unknown as typeof fetch,
    });
    await redeemToken("SECRETTOKEN", {
      removeFragment: () => {
        address.hash = "#/login";
      },
      login: (token) => api.login(token),
    });
    expect(seen).toHaveLength(1);
    expect(seen[0].hashAtSend).toBe("#/login");
    expect(seen[0].hashAtSend).not.toContain("SECRETTOKEN");
    expect(seen[0].body).toBe(JSON.stringify({ token: "SECRETTOKEN" }));
  });

  it("removes it first even when the request then fails", async () => {
    const order: string[] = [];
    await expect(
      redeemToken("t", {
        removeFragment: () => order.push("remove"),
        login: () => {
          order.push("login");
          return Promise.reject(new Error("refused"));
        },
      }),
    ).rejects.toThrow("refused");
    expect(order).toEqual(["remove", "login"]);
  });
});
