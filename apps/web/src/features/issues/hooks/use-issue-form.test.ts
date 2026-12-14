import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { loadEditorDraft } from "@/features/issues/editor-storage";
import { useIssueForm } from "@/features/issues/hooks/use-issue-form";
import { MAX_ITEMS } from "@/features/issues/model";

const defaultCapabilities = {
  canCreateIssue: true,
  canCreateIssueWithMetadata: true,
  canManageIssues: true,
};

describe("useIssueForm", () => {
  afterEach(() => {
    localStorage.clear();
    vi.restoreAllMocks();
  });

  it("handles create mode, Escape closing, chip inputs, review transition, and discardDraft", () => {
    const onClose = vi.fn();
    const onOperationRecorded = vi.fn();

    const { result } = renderHook(() =>
      useIssueForm({
        mode: "create",
        viewerKey: "real:ada",
        viewerLogin: "ada",
        repositoryId: "repo-1",
        demo: false,
        archived: false,
        capabilities: defaultCapabilities,
        capabilitiesLoading: false,
        capabilitiesError: null,
        onClose,
        onOperationRecorded,
      }),
    );

    expect(result.current.canEditAnything).toBe(true);
    expect(result.current.permissionNotice).toBeNull();

    // Add label via handleAddLabel and Enter key
    act(() => {
      result.current.setLabelInput("bug");
    });
    act(() => {
      result.current.handleAddLabel();
    });
    expect(result.current.fields.createLabels).toEqual(["bug"]);

    act(() => {
      result.current.setAssigneeInput("ada");
    });
    act(() => {
      result.current.onChipInputKeyDown("assignee")({
        key: "Enter",
        preventDefault: vi.fn(),
      } as unknown as React.KeyboardEvent<HTMLInputElement>);
    });
    expect(result.current.fields.createAssignees).toEqual(["ada"]);

    // Escape closes while not submitting
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    });
    expect(onClose).toHaveBeenCalledTimes(1);

    // Blocked Escape when submitting
    act(() => {
      result.current.setStep("submitting");
    });
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
    });
    expect(onClose).toHaveBeenCalledTimes(1);

    // Set title and goToReview
    act(() => {
      result.current.setStep("edit");
      result.current.setTitle("Fix crash");
    });
    act(() => {
      result.current.goToReview();
    });
    expect(result.current.step).toBe("review");

    // discardDraft clears fields and resets step
    act(() => {
      result.current.discardDraft();
    });
    expect(result.current.step).toBe("edit");
    expect(result.current.fields.title).toBe("");
    expect(result.current.fields.createLabels).toEqual([]);
  });

  it("handles update mode removal toggles and MAX_ITEMS cap", () => {
    const { result } = renderHook(() =>
      useIssueForm({
        mode: "update",
        issue: {
          number: 42,
          title: "Existing",
          state: "open",
          authorLogin: "ada",
          labels: ["bug", "docs"],
          assignees: ["ada"],
        },
        viewerKey: "real:ada",
        viewerLogin: "ada",
        repositoryId: "repo-1",
        demo: false,
        archived: false,
        capabilities: defaultCapabilities,
        capabilitiesLoading: false,
        capabilitiesError: null,
        onClose: vi.fn(),
        onOperationRecorded: vi.fn(),
      }),
    );

    expect(loadEditorDraft(null, "update").fields.targetState).toBe("");

    act(() => {
      result.current.toggleRemoveCurrentLabel("bug");
    });
    expect(result.current.fields.removeLabels).toEqual(["bug"]);

    // Toggle again unmarks removal
    act(() => {
      result.current.toggleRemoveCurrentLabel("bug");
    });
    expect(result.current.fields.removeLabels).toEqual([]);

    // Exceed MAX_ITEMS on remove
    for (let i = 0; i < MAX_ITEMS; i++) {
      act(() => {
        result.current.toggleRemoveCurrentAssignee(`user-${i}`);
      });
    }
    act(() => {
      result.current.toggleRemoveCurrentAssignee("overflow-user");
    });
    expect(result.current.validationError).toContain(`At most ${MAX_ITEMS}`);
  });
});
