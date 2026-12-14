import { afterEach, describe, expect, it, vi } from "vitest";
import { GraphQLUnavailableError, RepositoryAccessUnverifiedError } from "@/shared/api/errors";
import { getCsrfToken, graphqlQuery, guardedGraphql, restFetch, setCsrfToken } from "@/shared/api/transport";

describe("shared api transport", () => {
  afterEach(() => {
    setCsrfToken(null);
    vi.unstubAllGlobals();
  });

  it("stores and retrieves the CSRF token", () => {
    expect(getCsrfToken()).toBe("");
    setCsrfToken("tok-123");
    expect(getCsrfToken()).toBe("tok-123");
    setCsrfToken(null);
    expect(getCsrfToken()).toBe("");
  });

  it("adds X-CSRF-Token and Content-Type on mutating restFetch calls only", async () => {
    setCsrfToken("csrf-abc");
    const fetchMock = vi.fn().mockResolvedValue(new Response("{}"));
    vi.stubGlobal("fetch", fetchMock);

    await restFetch("/api/test");
    expect(fetchMock).toHaveBeenNthCalledWith(1, "/api/test", expect.objectContaining({
      method: undefined,
      headers: {},
      body: undefined,
    }));

    await restFetch("/api/test", { method: "POST", json: { ok: true }, headers: { "X-Extra": "1" } });
    expect(fetchMock).toHaveBeenNthCalledWith(2, "/api/test", expect.objectContaining({
      method: "POST",
      headers: { "X-Extra": "1", "X-CSRF-Token": "csrf-abc", "Content-Type": "application/json" },
      body: JSON.stringify({ ok: true }),
    }));
  });

  it("maps network TypeError, 502/503/504, and aborted requests in graphqlQuery", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));
    await expect(graphqlQuery("{ ping }", {})).rejects.toBeInstanceOf(GraphQLUnavailableError);

    const controller = new AbortController();
    controller.abort();
    const abortErr = new TypeError("aborted");
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(abortErr));
    await expect(graphqlQuery("{ ping }", {}, controller.signal)).rejects.toBe(abortErr);

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 503 })));
    await expect(graphqlQuery("{ ping }", {})).rejects.toBeInstanceOf(GraphQLUnavailableError);

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 500 })));
    await expect(graphqlQuery("{ ping }", {})).rejects.toThrow("Unable to load repositories");

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ data: { ok: true } }), { status: 200 })));
    await expect(graphqlQuery<{ ok: boolean }>("{ ok }", {})).resolves.toEqual({ data: { ok: true } });
  });

  it("handles ACCESS_UNVERIFIED, GraphQL errors, and success in guardedGraphql", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation(() =>
        Promise.resolve(
          new Response(
            JSON.stringify({ errors: [{ extensions: { code: "ACCESS_UNVERIFIED", retryAt: "2026-11-17T08:00:00Z" } }] }),
            { status: 200 },
          ),
        ),
      ),
    );
    await expect(guardedGraphql("{ x }", {}, "fallback")).rejects.toEqual(
      expect.objectContaining({ name: "Error", retryAt: "2026-11-17T08:00:00Z" }),
    );
    await expect(guardedGraphql("{ x }", {}, "fallback")).rejects.toBeInstanceOf(RepositoryAccessUnverifiedError);

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ data: null, errors: [{ message: "boom" }] }), { status: 200 })));
    await expect(guardedGraphql("{ x }", {}, "Custom fallback")).rejects.toThrow("Custom fallback");

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ data: { value: 42 } }), { status: 200 })));
    await expect(guardedGraphql<{ value: number }>("{ value }", {}, "fallback")).resolves.toEqual({ value: 42 });
  });
});
