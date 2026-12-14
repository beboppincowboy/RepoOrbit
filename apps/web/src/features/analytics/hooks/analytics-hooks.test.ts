import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useCrossRepositoryOverview } from "@/features/analytics/hooks/use-cross-repository-overview";
import { useFold } from "@/features/analytics/hooks/use-fold";
import { useRepositoryOverview } from "@/features/analytics/hooks/use-repository-overview";
import { useWriteRefresh } from "@/features/analytics/hooks/use-write-refresh";
import type { ViewerSession } from "@/shared/api/transport";

const demoSession: ViewerSession = { mode: "demo", user: null, csrfToken: null };

function createWrapper(qc: QueryClient) {
  return ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: qc }, children);
}

describe("analytics hooks", () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  it("toggles and persists fold state in useFold", () => {
    const { result } = renderHook(() => useFold("fold:test"));
    expect(result.current[0]).toEqual({});

    act(() => {
      result.current[1]("section-a");
    });
    expect(result.current[0]).toEqual({ "section-a": true });
    expect(JSON.parse(localStorage.getItem("fold:test") ?? "{}")).toEqual({ "section-a": true });
  });

  it("invalidates write and read queries in useWriteRefresh", () => {
    const qc = new QueryClient();
    const invalidateSpy = vi.spyOn(qc, "invalidateQueries");
    const onWriteRecorded = vi.fn();

    const { result } = renderHook(() => useWriteRefresh(demoSession, "repo-1", onWriteRecorded), {
      wrapper: createWrapper(qc),
    });

    act(() => {
      result.current.handleWriteRecorded({
        id: 1,
        repositoryId: 10,
        kind: "create",
        state: "succeeded",
        issueNumber: 5,
        draft: null,
        actor: "ada",
        createdAt: "2026-11-17T08:00:00Z",
        updatedAt: "2026-11-17T08:00:00Z",
        outcome: null,
      });
    });
    expect(onWriteRecorded).toHaveBeenCalledTimes(1);
    expect(invalidateSpy).toHaveBeenCalledTimes(4);

    act(() => {
      result.current.handleBoardWrite();
    });
    expect(invalidateSpy).toHaveBeenCalledTimes(8);
  });

  it("loads useCrossRepositoryOverview and useRepositoryOverview", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((_url: string, init?: RequestInit) => {
        const body = String(init?.body ?? "");
        if (body.includes("CrossRepositoryOverview")) {
          return Promise.resolve(new Response(JSON.stringify({ data: { crossRepositoryOverview: { days: 30, repositoriesCounted: 1 } } })));
        }
        if (body.includes("RepositoryOverview")) {
          return Promise.resolve(
            new Response(
              JSON.stringify({
                data: {
                  repositoryOverview: {
                    fullName: "org/repo",
                    private: false,
                    syncState: "demo",
                    activity: {
                      synchronized: true,
                      message: "ok",
                      issues: null,
                      pullRequests: null,
                      releases: null,
                      reviews: null,
                      comments: null,
                      issueEvents: null,
                      futureResources: [],
                      archived: false,
                    },
                  },
                },
              }),
            ),
          );
        }
        if (body.includes("SelectedRepositories")) {
          return Promise.resolve(
            new Response(
              JSON.stringify({
                data: {
                  selectedRepositories: {
                    nodes: [{ id: "repo-1", fullName: "org/repo", description: "", syncState: "demo", metadataStatus: null }],
                    endCursor: null,
                    hasNextPage: false,
                    withheld: 0,
                    retryAt: null,
                  },
                },
              }),
            ),
          );
        }
        return Promise.resolve(new Response(JSON.stringify({ data: {} })));
      }),
    );

    const { result: cross } = renderHook(() => useCrossRepositoryOverview(demoSession, 30, true), {
      wrapper: createWrapper(qc),
    });
    await waitFor(() => expect(cross.current.isSuccess).toBe(true));
    expect(cross.current.data?.overview).toMatchObject({ days: 30, repositoriesCounted: 1 });

    const { result: single } = renderHook(() => useRepositoryOverview(demoSession, "repo-1", 30), {
      wrapper: createWrapper(qc),
    });
    await waitFor(() => expect(single.current.overview).toBeTruthy());
    expect(single.current.overview?.fullName).toBe("org/repo");
    expect(single.current.unavailable).toBe(false);
  });
});
