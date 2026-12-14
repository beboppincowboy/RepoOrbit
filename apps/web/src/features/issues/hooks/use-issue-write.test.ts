import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { loadEditorDraft } from "@/features/issues/editor-storage";
import { useIssueWrite } from "@/features/issues/hooks/use-issue-write";

describe("useIssueWrite", () => {
  afterEach(() => {
    localStorage.clear();
    vi.unstubAllGlobals();
  });

  it("submits issue create, confirms success, and resets via resetWrite", async () => {
    const onOperationRecorded = vi.fn();
    const setValidationError = vi.fn();
    const op = {
      id: 1,
      kind: "create" as const,
      state: "succeeded" as const,
      issueNumber: 99,
      issue: { number: 99, title: "New", body: "", state: "open", authorLogin: "ada", labels: [], assignees: [] },
      outcome: null,
    };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify(op), { status: 200 })));

    const initial = loadEditorDraft(null, "create");
    const fields = { ...initial.fields, title: "New issue" };

    const { result } = renderHook(() =>
      useIssueWrite({
        isCreate: true,
        issueNumber: 0,
        repositoryId: "repo-1",
        storageKey: "draft:create:repo-1",
        demo: false,
        canEditAnything: true,
        fields,
        initial: initial.write,
        setValidationError,
        onOperationRecorded,
      }),
    );

    await act(async () => {
      await result.current.submitWrite();
    });

    expect(result.current.step).toBe("confirmed");
    expect(result.current.lastOperation).toEqual(op);
    expect(onOperationRecorded).toHaveBeenCalledWith(op);

    act(() => {
      result.current.resetWrite();
    });
    expect(result.current.step).toBe("edit");
    expect(result.current.lastOperation).toBeNull();
    expect(result.current.idempotencyKey).toBeNull();
  });

  it("handles unknown state, duplicate create inspection, and recheck validation", async () => {
    const setValidationError = vi.fn();
    const onOperationRecorded = vi.fn();

    vi.stubGlobal(
      "fetch",
      vi.fn().mockResolvedValue(
        new Response(
          JSON.stringify({
            error: "duplicate_idempotency_key",
            operationId: 77,
          }),
          { status: 409 },
        ),
      ),
    );

    const initial = loadEditorDraft(null, "create");
    const fields = { ...initial.fields, title: "Dup issue" };

    const { result } = renderHook(() =>
      useIssueWrite({
        isCreate: true,
        issueNumber: 0,
        repositoryId: "repo-1",
        storageKey: "draft:create:repo-1",
        demo: false,
        canEditAnything: true,
        fields,
        initial: initial.write,
        setValidationError,
        onOperationRecorded,
      }),
    );

    await act(async () => {
      await result.current.submitWrite();
    });

    expect(result.current.step).toBe("unknown");
    expect(result.current.duplicateOperationId).toBe(77);

    // Inspect duplicate operation -> succeeded
    const confirmedOp = { id: 77, kind: "create" as const, state: "succeeded" as const, issueNumber: 12, outcome: null };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify(confirmedOp), { status: 200 })));

    await act(async () => {
      await result.current.inspectDuplicateOperation();
    });
    expect(result.current.step).toBe("confirmed");
    expect(result.current.duplicateOperationId).toBeNull();

    // Validation error when rechecking create without a positive issue number
    act(() => {
      result.current.setRecheckNumber("abc");
    });
    await act(async () => {
      await result.current.handleRecheck();
    });
    expect(result.current.recheckError).toContain("positive GitHub issue number");
  });
});
