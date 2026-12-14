import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useBoardCards } from "@/features/board/hooks/use-board-cards";
import type { ViewerSession } from "@/shared/api/transport";

const realSession: ViewerSession = { mode: "real", user: { login: "ada", demo: false }, csrfToken: "tok" };

function createWrapper(qc: QueryClient) {
  return ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: qc }, children);
}

describe("board hooks", () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  it("loads board, stages a card move, discards it, and saves reviewed cards", async () => {
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const onGitHubWrite = vi.fn();

    vi.stubGlobal(
      "fetch",
      vi.fn().mockImplementation((url: string) => {
        if (url === "/graphql") {
          return Promise.resolve(
            new Response(
              JSON.stringify({
                data: {
                  repositoryBoard: {
                    statusLabels: true,
                    truncated: false,
                    issues: [
                      {
                        number: 10,
                        title: "Board task",
                        url: "https://github.com/o/r/issues/10",
                        state: "open",
                        updatedAt: "2026-11-17T08:00:00Z",
                        authorLogin: "ada",
                        labels: ["status:todo"],
                        assignees: [],
                        status: "todo",
                        multipleStatus: false,
                      },
                    ],
                  },
                },
              }),
              { status: 200 },
            ),
          );
        }
        return Promise.resolve(
          new Response(
            JSON.stringify({ id: 1, kind: "update", state: "succeeded", issueNumber: 10, outcome: null }),
            { status: 200 },
          ),
        );
      }),
    );

    const { result } = renderHook(
      () =>
        useBoardCards({
          session: realSession,
          repositoryId: "repo-1",
          openIssue: undefined,
          saver: { login: "ada", assignable: true },
          capabilities: {
            canCreateIssue: true,
            canCreateIssueWithMetadata: true,
            canManageIssues: true,
          },
          capabilitiesError: null,
          onGitHubWrite,
        }),
      { wrapper: createWrapper(qc) },
    );

    await waitFor(() => expect(result.current.board).toBeTruthy());
    expect(result.current.blocked).toBeNull();

    const issue = result.current.board!.issues[0];

    // Stage move to in_progress
    await act(async () => {
      await result.current.stage(issue, { status: "in_progress", assigneesAdd: [], assigneesRemove: [] });
    });
    expect(result.current.cards).toHaveLength(1);
    expect(result.current.cards[0]).toMatchObject({ number: 10, phase: "staged" });

    // Discard staged card
    await act(async () => {
      await result.current.discard(10);
    });
    expect(result.current.cards).toHaveLength(0);

    // Re-stage and confirmSave
    await act(async () => {
      await result.current.stage(issue, { status: "in_progress", assigneesAdd: [], assigneesRemove: [] });
    });
    const closeReview = vi.fn();
    await act(async () => {
      await result.current.confirmSave(result.current.cards, closeReview);
    });
    expect(closeReview).toHaveBeenCalledTimes(1);
    expect(onGitHubWrite).toHaveBeenCalledTimes(1);
    expect(result.current.cards).toHaveLength(0);
  });
});
