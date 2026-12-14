import { createElement, type ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useWorkspaceEditor } from "@/features/issues/hooks/use-workspace-editor";

function createWrapper() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client: qc }, children);
}

describe("useWorkspaceEditor", () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  it("manages openNewIssue, openEditIssue, switchToEditIssue, closeEditor, and demo assigneeSuggestions", () => {
    const onShowEditor = vi.fn();
    const onHideEditor = vi.fn();

    const { result, rerender } = renderHook(
      ({ editor }: { editor: "new" | number | undefined }) =>
        useWorkspaceEditor({
          viewerKey: "demo:",
          repositoryId: "repo-1",
          demo: true,
          frozen: false,
          overview: {
            contributors: [
              { login: "ada", isBot: false },
              { login: "dependabot[bot]", isBot: true },
            ],
          },
          tab: "issues",
          editor,
          onShowEditor,
          onHideEditor,
        }),
      {
        initialProps: { editor: undefined as "new" | number | undefined },
        wrapper: createWrapper(),
      },
    );

    expect(result.current.editorOpen).toBe(false);
    expect(result.current.assigneeSuggestions).toEqual(["ada"]);

    act(() => {
      result.current.openNewIssue();
    });
    expect(onShowEditor).toHaveBeenCalledWith("new");

    act(() => {
      result.current.switchToEditIssue(15, {
        number: 15,
        url: "https://github.com/o/r/issues/15",
        title: "Confirmed",
        state: "open",
        labels: ["bug"],
        assignees: ["ada"],
      });
    });
    expect(onShowEditor).toHaveBeenCalledWith(15);

    rerender({ editor: 15 });
    expect(result.current.editorOpen).toBe(true);
    expect(result.current.editingIssue).toMatchObject({ number: 15, title: "Confirmed" });

    act(() => {
      result.current.closeEditor();
    });
    expect(onHideEditor).toHaveBeenCalledTimes(1);
  });
});
