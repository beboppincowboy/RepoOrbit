import { afterEach, describe, expect, it, vi } from "vitest";
import {
  fetchRepositoryDetails,
  fetchSelectedRepositoryDetailsPage,
  fetchSelectedRepositoryMetadataPage,
  ownedRepositories,
  refreshActivity,
  setFollowed,
  setSelected,
  starredRepositories,
} from "@/features/repositories/api";

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status });
}

describe("repositories api", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("validates ID count and maps available, access-denied, and access-unverified repository details", async () => {
    await expect(fetchRepositoryDetails([])).rejects.toThrow(RangeError);
    await expect(fetchRepositoryDetails(["1", "2", "3", "4", "5", "6", "7", "8", "9"])).rejects.toThrow(RangeError);

    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        jsonResponse({
          data: {
            a0: { activity: null },
            r0: { nodes: [], hasNextPage: false, withheld: 0, retryAt: null },
            a1: null,
            r1: null,
            a2: null,
            r2: { nodes: [], hasNextPage: false, withheld: 1, retryAt: "2026-11-17T08:00:00Z" },
          },
          errors: [{ path: ["a2"], extensions: { code: "ACCESS_UNVERIFIED", retryAt: "2026-11-17T08:05:00Z" } }],
        }),
      ),
    );

    const details = await fetchRepositoryDetails(["id0", "id1", "id2"]);
    expect(details).toEqual([
      { state: "available", activity: null, issues: { nodes: [], hasNextPage: false, withheld: 0, retryAt: null } },
      { state: "access-denied" },
      { state: "access-unverified", retryAt: "2026-11-17T08:05:00Z" },
    ]);
  });

  it("fetches selected repository metadata and enriches detail batches", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        jsonResponse({
          data: {
            selectedRepositories: {
              nodes: [{ id: "r1", fullName: "o/r1", description: "", syncState: "demo", metadataStatus: null }],
              endCursor: null,
              hasNextPage: false,
              withheld: 0,
              retryAt: null,
            },
          },
        }),
      ),
    );
    const meta = await fetchSelectedRepositoryMetadataPage(null);
    expect(meta.nodes).toHaveLength(1);

    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        jsonResponse({
          data: {
            a0: { activity: null },
            r0: { nodes: [], hasNextPage: false, withheld: 0, retryAt: null },
          },
        }),
      ),
    );
    const page = await fetchSelectedRepositoryDetailsPage(Promise.resolve(meta));
    expect(page.batches).toHaveLength(1);
    expect(page.batches[0].details?.[0].state).toBe("available");
  });

  it("handles REST endpoints for owned, starred, selection, follow, and refreshActivity", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ repositories: [], nextPage: 2 })));
    await expect(ownedRepositories(1)).resolves.toEqual({ repositories: [], nextPage: 2 });

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ repositories: [], nextPage: 2 })));
    await expect(starredRepositories(1, true)).resolves.toEqual({ repositories: [], nextPage: 2 });

    vi.stubGlobal("fetch", vi.fn().mockImplementation(() => Promise.resolve(new Response(null, { status: 204 }))));
    await expect(setSelected("r1", true)).resolves.toBeUndefined();
    await expect(setFollowed("r1", false)).resolves.toBeUndefined();

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 503 })));
    await expect(setSelected("r1", false)).rejects.toThrow("GitHub could not verify access");
    await expect(setFollowed("r1", true)).rejects.toThrow("GitHub could not verify access");

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ state: "coalesced" }, 202)));
    await expect(refreshActivity("r1")).resolves.toBe("coalesced");

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 409 })));
    await expect(refreshActivity("r1")).rejects.toThrow("repeated failures");
  });
});
