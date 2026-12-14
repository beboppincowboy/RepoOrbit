import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  cancelDetailRetries,
  currentAccessSeq,
  flattenSelectedRepositoryRows,
  newerRejection,
  recordAccessDenied,
  recordAccessUnverified,
  recordAccessVerified,
  recordOverviewSnapshot,
  recordOverviewUnavailable,
  recordRepositoryRemoved,
  resetViewerSelection,
  retryDetailBatch,
  selectFailedDetailBatches,
  selectRepositoryVisibility,
  selectVisibleRows,
  selectWithheldSummary,
  useRepositoryVisibility,
  useSelectedRepositories,
  useSelectedRepositoryMetadata,
  useSelectionVisibility,
  viewerKeyOf,
} from "@/features/repositories/access-store";
import { repositorySnapshotKey, selectedRepositoriesKey } from "@/features/repositories/query-keys";
import { GraphQLUnavailableError, RepositoryAccessUnverifiedError } from "@/shared/api/errors";
import type { ViewerSession } from "@/shared/api/transport";

const session: ViewerSession = { mode: "real", user: { login: "ada", demo: false }, csrfToken: "tok" };

function createWrapper(queryClient: QueryClient) {
  return ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: queryClient }, children);
}

describe("access-store", () => {
  afterEach(() => {
    const qc = new QueryClient();
    resetViewerSelection(qc, session);
    vi.unstubAllGlobals();
  });

  it("computes viewerKeyOf and sequences access outcomes", () => {
    expect(viewerKeyOf(session)).toBe("real:ada");
    expect(viewerKeyOf({ mode: "demo", user: null, csrfToken: null })).toBe("demo:");

    const qc = new QueryClient();
    const seqBefore = currentAccessSeq();
    expect(recordAccessVerified(session, "r1")).toBe(true);

    recordAccessUnverified(qc, session, "r1", "2026-11-17T08:00:00Z", { preserveSnapshot: true });
    expect(recordAccessVerified(session, "r1", seqBefore)).toBe(false);

    recordAccessDenied(qc, session, "r1");
    // Repeat denial advances seq without re-notifying
    recordAccessDenied(qc, session, "r1");
    expect(newerRejection({ status: "denied", seq: currentAccessSeq() }, seqBefore)?.status).toBe("denied");
    expect(newerRejection({ status: "verified", seq: currentAccessSeq() }, seqBefore)).toBeNull();
  });

  it("records overview snapshots and unavailability", () => {
    const qc = new QueryClient();
    const seqBefore = currentAccessSeq();

    recordOverviewSnapshot(qc, session, "r-pub", 30, { private: false }, seqBefore);
    expect(qc.getQueryData(repositorySnapshotKey(session, "r-pub", 30))).toEqual({ private: false });

    recordOverviewSnapshot(qc, session, "r-priv", 30, { private: true }, seqBefore);
    expect(qc.getQueryData(repositorySnapshotKey(session, "r-priv", 30))).toBeUndefined();

    recordOverviewUnavailable(qc, session, "r-pub", new GraphQLUnavailableError("offline"), seqBefore);
    expect(qc.getQueryData(repositorySnapshotKey(session, "r-pub", 30))).toEqual({ private: false });

    recordOverviewUnavailable(qc, session, "r-pub", new RepositoryAccessUnverifiedError("2026-11-17T08:00:00Z"), seqBefore);
    expect(qc.getQueryData(repositorySnapshotKey(session, "r-pub", 30))).toEqual({ private: false });

    recordOverviewUnavailable(qc, session, "r-pub", new Error("fatal"), seqBefore);
    expect(qc.getQueryData(repositorySnapshotKey(session, "r-pub", 30))).toBeUndefined();

    recordRepositoryRemoved(qc, session, "r-removed");
    const { result } = renderHook(() => useRepositoryVisibility(session, "r-removed"), { wrapper: createWrapper(qc) });
    expect(result.current?.status).toBe("denied");
  });

  it("subscribes to visibility hooks and selects visible rows and withheld summary", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((_url: string, init?: RequestInit) => {
        const body = String(init?.body ?? "");
        if (body.includes("SelectedRepositories")) {
          return Promise.resolve(
            new Response(
              JSON.stringify({
                data: {
                  selectedRepositories: {
                    nodes: [
                      { id: "r1", fullName: "org/one", description: "", syncState: "demo", metadataStatus: null },
                      { id: "r2", fullName: "org/two", description: "", syncState: "demo", metadataStatus: null },
                    ],
                    endCursor: null,
                    hasNextPage: false,
                    withheld: 1,
                    retryAt: "2026-11-17T08:00:00Z",
                  },
                },
              }),
              { status: 200 },
            ),
          );
        }
        return Promise.resolve(
          new Response(
            JSON.stringify({
              data: {
                a0: { activity: null },
                r0: { nodes: [], hasNextPage: false, withheld: 0, retryAt: null },
                a1: null,
                r1: null,
              },
            }),
            { status: 200 },
          ),
        );
      }),
    );

    const { result } = renderHook(
      () => {
        const visibility = useSelectionVisibility(session);
        const metadata = useSelectedRepositoryMetadata(session);
        const selection = useSelectedRepositories(session);
        const rows = selectVisibleRows(metadata, selection, visibility);
        return {
          visibility,
          metadata,
          selection,
          rows,
          flat: flattenSelectedRepositoryRows(selection),
          r1: selectRepositoryVisibility(metadata, selection, visibility.get("r1"), "r1"),
          missing: selectRepositoryVisibility(metadata, selection, visibility.get("missing"), "missing"),
          withheld: selectWithheldSummary(metadata, selection, rows, visibility),
          failedBatches: selectFailedDetailBatches(selection),
        };
      },
      { wrapper: createWrapper(qc) },
    );

    await waitFor(() => {
      expect(result.current.rows).toHaveLength(2);
    });

    expect(result.current.rows[0]).toMatchObject({ availability: "available", displayName: "one", canRevealName: true });
    expect(result.current.rows[1]).toMatchObject({ availability: "denied", displayName: "Repository", canRevealName: false });
    expect(result.current.flat).toHaveLength(2);
    expect(result.current.r1.availability).toBe("available");
    expect(result.current.missing.availability).toBe("loading");
    expect(result.current.withheld).toMatchObject({ withheldCount: 1, retryAt: "2026-11-17T08:00:00Z", limited: true });
    expect(result.current.failedBatches).toEqual([]);
  });

  it("retries failed detail batches and supports cancelDetailRetries", async () => {
    const qc = new QueryClient();
    const batch = {
      repositories: [{ id: "r1", fullName: "org/one", description: "", syncState: "demo" as const, metadataStatus: null }],
      details: null,
    };
    qc.setQueryData(selectedRepositoriesKey(session), {
      pages: [{ batches: [batch], endCursor: null, hasNextPage: false, withheld: 0, retryAt: null, startedAtSeq: 0 }],
      pageParams: [null],
    });

    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(
          JSON.stringify({
            data: { a0: { activity: null }, r0: { nodes: [], hasNextPage: false, withheld: 0, retryAt: null } },
          }),
          { status: 200 },
        ),
      ),
    );

    await act(async () => {
      await retryDetailBatch(qc, session, batch);
    });

    const updated = qc.getQueryData<{ pages: { batches: { details: { state: string }[] | null }[] }[] }>(selectedRepositoriesKey(session));
    expect(updated?.pages[0].batches[0].details?.[0].state).toBe("available");

    cancelDetailRetries(session);
  });
});
