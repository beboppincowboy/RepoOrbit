import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useBoardCards } from "@/features/board/hooks/use-board-cards";
import type { BoardIssue } from "@/features/board/api";
import type { BoardTarget } from "@/features/board/model";
import type { ViewerSession } from "@/shared/api/transport";

const realSession: ViewerSession = { mode: "real", user: { login: "ada", demo: false }, csrfToken: "tok" };
const demoSession: ViewerSession = { mode: "demo", user: { login: "demo", demo: true }, csrfToken: "tok" };
const issue = { number: 10, title: "Board task", url: "https://github.com/o/r/issues/10", state: "open", updatedAt: "2026-11-17T08:00:00Z", authorLogin: "ada", labels: ["status:todo"], assignees: [], status: "todo", multipleStatus: false } satisfies BoardIssue;
const boardResponse = () => new Response(JSON.stringify({ data: { repositoryBoard: { statusLabels: true, truncated: false, issues: [issue] } } }), { status: 200 });

function setup(session: ViewerSession, write: () => Response) {
  vi.stubGlobal("fetch", vi.fn().mockImplementation((url: string) => Promise.resolve(url === "/graphql" ? boardResponse() : write())));
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const onGitHubWrite = vi.fn();
  const hook = renderHook(() => useBoardCards({
    session, repositoryId: "repo-1", openIssue: undefined, saver: { login: "ada", assignable: true },
    capabilities: { canCreateIssue: true, canCreateIssueWithMetadata: true, canManageIssues: true }, capabilitiesError: null, onGitHubWrite,
  }), { wrapper: ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: qc }, children) });
  return { ...hook, onGitHubWrite };
}

const move: BoardTarget = { status: "in_progress", assigneesAdd: [], assigneesRemove: [] };

describe("useBoardCards", () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  it("loads board, stages a card move, discards it, and saves reviewed cards", async () => {
    const { result, onGitHubWrite } = setup(realSession, () =>
      new Response(JSON.stringify({ id: 1, kind: "update", state: "succeeded", issueNumber: 10, outcome: null })),
    );

    await waitFor(() => expect(result.current.board).toBeTruthy());
    expect(result.current.blocked).toBeNull();

    const issue = result.current.board!.issues[0];

    await act(async () => {
      await result.current.stage(issue, move);
    });
    expect(result.current.cards).toHaveLength(1);
    expect(result.current.cards[0]).toMatchObject({ number: 10, phase: "staged" });

    await act(async () => {
      await result.current.discard(10);
    });
    expect(result.current.cards).toHaveLength(0);

    await act(async () => {
      await result.current.stage(issue, move);
    });
    const closeReview = vi.fn();
    await act(async () => {
      await result.current.confirmSave(result.current.cards, closeReview);
    });
    expect(closeReview).toHaveBeenCalledTimes(1);
    expect(onGitHubWrite).toHaveBeenCalledTimes(1);
    expect(result.current.cards).toHaveLength(0);
  });

  it("blocks staging, saving and recovery in demo mode", async () => {
    const { result } = setup(demoSession, () => new Response("{}"));
    await waitFor(() => expect(result.current.board).toBeTruthy());
    expect(result.current.blocked).not.toBeNull();
    await act(() => result.current.stage(result.current.board!.issues[0], move));
    expect(result.current.cards).toHaveLength(0);
    expect(await result.current.recover(10)).toBeNull();
    const close = vi.fn();
    await act(() => result.current.confirmSave([], close));
    expect(close).not.toHaveBeenCalled();
  });

  it("unstages a card moved back to where it started", async () => {
    const { result } = setup(realSession, () => new Response("{}"));
    await waitFor(() => expect(result.current.board).toBeTruthy());
    const row = result.current.board!.issues[0];
    await act(() => result.current.stage(row, move));
    expect(result.current.cards).toHaveLength(1);
    await act(() => result.current.stage(row, { status: "todo", assigneesAdd: [], assigneesRemove: [] }));
    expect(result.current.cards).toHaveLength(0);
  });

  it("reloads cards when another tab changes storage", async () => {
    const { result } = setup(realSession, () => new Response("{}"));
    await waitFor(() => expect(result.current.board).toBeTruthy());
    await act(() => result.current.stage(result.current.board!.issues[0], move));
    const stored = Object.keys(localStorage);
    expect(stored.length).toBeGreaterThan(0);
    localStorage.clear();
    act(() => { window.dispatchEvent(new StorageEvent("storage", { key: stored[0], newValue: null })); });
    expect(result.current.cards).toHaveLength(0);
  });

  it("recovers nothing for an issue without a card", async () => {
    const { result, onGitHubWrite } = setup(realSession, () => new Response("{}"));
    await waitFor(() => expect(result.current.board).toBeTruthy());
    let error: string | null = "unset";
    await act(async () => { error = await result.current.recover(10); });
    expect(error).toBeNull();
    expect(onGitHubWrite).not.toHaveBeenCalled();
    expect(result.current.saving).toBe(false);
  });

  it("reports a failed save and keeps the review closable", async () => {
    const { result } = setup(realSession, () => new Response(JSON.stringify({ message: "nope" }), { status: 500 }));
    await waitFor(() => expect(result.current.board).toBeTruthy());
    await act(() => result.current.stage(result.current.board!.issues[0], move));
    const close = vi.fn();
    await act(() => result.current.confirmSave(result.current.cards, close));
    expect(close).toHaveBeenCalledOnce();
    expect(result.current.saving).toBe(false);
    act(() => result.current.setSaveNotice(null));
    expect(result.current.saveNotice).toBeNull();
  });
});
