import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { WriteOperation } from "@/features/issues/api";
import { WriteHistory } from "@/features/issues/write-history";

function wrap(ui: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>);
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const base = { repositoryId: 1, actor: "ada", createdAt: "2026-01-02T03:04:00Z", updatedAt: "2026-01-02T03:04:00Z" };
const ops: WriteOperation[] = [
  { ...base, id: 1, kind: "create", state: "succeeded", issueNumber: 7, draft: { title: "Bug", labels: ["bug"], assignees: ["ada"] }, outcome: { issue: { number: 7, url: "https://github.com/o/r/issues/7", state: "open", labels: [], assignees: [] } } },
  { ...base, id: 2, kind: "update", state: "failed", issueNumber: 8, draft: { labels: { add: ["a"], remove: ["b"] }, assignees: { add: ["x"], remove: ["y"] }, state: "closed" }, outcome: { error: "boom", unapplied: ["label a"], issue: { number: 8, url: "javascript:alert(1)", state: "closed", labels: ["a"], assignees: ["x"] } } },
  { ...base, id: 3, kind: "status_labels", state: "succeeded", issueNumber: null, draft: { labels: ["status:todo", "status:done"] }, outcome: { created: ["status:todo"] } },
  { ...base, id: 3, kind: "cleanup", actor: "", state: "unknown", issueNumber: 9, draft: { label: "status:todo" }, outcome: null },
  { ...base, id: 4, kind: "update", state: "succeeded", issueNumber: 10, draft: null, outcome: { redacted: true, unappliedCount: 2 } },
  { ...base, id: 5, kind: "create", state: "failed", issueNumber: 11, draft: { title: "T" }, outcome: null },
  { ...base, id: 6, kind: "create", state: "unknown", issueNumber: null, draft: { title: "Maybe" }, outcome: null, searchUrl: "https://github.com/search" },
  { ...base, id: 7, kind: "update", state: "unknown", issueNumber: 12, draft: {}, outcome: null },
];

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

describe("WriteHistory", () => {
  it("shows demo and frozen notices without fetching", () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    wrap(<WriteHistory repositoryId="r" viewerKey="v" demo frozen={false} onResolved={vi.fn()} onEditIssue={vi.fn()} />);
    expect(screen.getByText(/Demo mode/)).toBeTruthy();
    cleanup();
    wrap(<WriteHistory repositoryId="r" viewerKey="v" demo={false} frozen onResolved={vi.fn()} onEditIssue={vi.fn()} />);
    expect(screen.getByText(/needs a live connection/)).toBeTruthy();
    expect(fetch).not.toHaveBeenCalled();
  });

  it("shows an empty list and an error with retry", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ operations: [] })));
    wrap(<WriteHistory repositoryId="r" viewerKey="v" demo={false} frozen={false} onResolved={vi.fn()} onEditIssue={vi.fn()} />);
    expect(await screen.findByText(/No issue write operations/)).toBeTruthy();
    cleanup();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ error: "nope" }, 500)));
    wrap(<WriteHistory repositoryId="r" viewerKey="v" demo={false} frozen={false} onResolved={vi.fn()} onEditIssue={vi.fn()} />);
    expect(await screen.findByRole("alert")).toBeTruthy();
    fireEvent.click(screen.getByText("Retry"));
  });

  it("renders every operation kind and handles rechecks and edits", async () => {
    const recheckResult = { ...ops[6], state: "succeeded", issueNumber: 13 };
    const fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.includes("/write-operations/6/recheck")) return json(recheckResult);
      if (url.includes("/write-operations/7/recheck")) return json({ error: "down" }, 500);
      return json({ operations: ops });
    });
    vi.stubGlobal("fetch", fetch);
    const onResolved = vi.fn();
    const onEditIssue = vi.fn();
    wrap(<WriteHistory repositoryId="r" viewerKey="v" demo={false} frozen={false} onResolved={onResolved} onEditIssue={onEditIssue} />);

    expect(await screen.findByText(/Create "Bug" · labels: bug · assignees: @ada/)).toBeTruthy();
    expect(screen.getByText(/\+labels: a · -labels: b · \+assignees: @x · -assignees: @y · state → closed/)).toBeTruthy();
    expect(screen.getByText(/created: status:todo · confirmed present: status:done/)).toBeTruthy();
    expect(screen.getByText(/retries the removal on its own/)).toBeTruthy();
    expect(screen.getByText(/2 requested changes were not applied/)).toBeTruthy();
    expect(screen.getByText("Draft removed (redacted)")).toBeTruthy();
    expect(screen.getByText("Unapplied: label a")).toBeTruthy();
    expect(screen.getByText("boom")).toBeTruthy();
    expect(screen.getByText("Search GitHub ↗")).toBeTruthy();

    fireEvent.click(screen.getByText("Edit issue #11"));
    expect(onEditIssue).toHaveBeenCalledWith(11, undefined);

    // Invalid issue number is rejected before any request.
    const form = screen.getByLabelText("Issue number for operation #6").closest("form")!;
    fireEvent.submit(form);
    expect(await screen.findByText(/Enter a valid GitHub issue number/)).toBeTruthy();

    fireEvent.change(screen.getByLabelText("Issue number for operation #6"), { target: { value: "13" } });
    fireEvent.submit(form);
    await vi.waitFor(() => expect(onResolved).toHaveBeenCalledWith(recheckResult));

    const buttons = screen.getAllByText("Recheck");
    fireEvent.click(buttons[buttons.length - 1]);
    expect(await screen.findByRole("alert")).toBeTruthy();

    fireEvent.click(screen.getByText("Refresh"));
  });
});
