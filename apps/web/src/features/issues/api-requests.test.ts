import { afterEach, describe, expect, it, vi } from "vitest";
import {
  disableStatusLabels,
  enableStatusLabels,
  fetchAssignableUsers,
  fetchIssueCapabilities,
  fetchIssueDelivery,
  fetchStatusLabels,
  fetchWorkspaceIssue,
  fetchWorkspaceIssues,
  fetchWriteOperation,
  fetchWriteOperations,
  recheckWriteOperation,
  submitIssueCreate,
  submitIssueUpdate,
} from "@/features/issues/api";
import { RepositoryAccessUnverifiedError } from "@/shared/api/errors";
import { IssueWriteError } from "@/features/issues/write-errors";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
const signal = new AbortController().signal;

afterEach(() => vi.unstubAllGlobals());

describe("issues api", () => {
  it("reads issues, delivery, and handles withheld or failed GraphQL", async () => {
    const issues = { nodes: [{ id: "1", number: 1 }], withheld: 0, retryAt: null, hasNextPage: false, endCursor: null };
    vi.stubGlobal("fetch", vi.fn().mockImplementation(async () => json({ data: { issues, issueDelivery: { issueNumber: 1 } } })));
    expect((await fetchWorkspaceIssues("r", null, signal)).nodes).toHaveLength(1);
    expect(await fetchWorkspaceIssue("r", 1, signal)).toEqual(issues.nodes[0]);
    expect(await fetchIssueDelivery("r", 1, signal)).toEqual({ issueNumber: 1 });

    vi.stubGlobal("fetch", vi.fn().mockImplementation(async () => json({ data: { issues: { ...issues, nodes: [], withheld: 1, retryAt: "t" } } })));
    await expect(fetchWorkspaceIssues("r", null, signal)).rejects.toBeInstanceOf(RepositoryAccessUnverifiedError);
    await expect(fetchWorkspaceIssue("r", 1, signal)).rejects.toBeInstanceOf(RepositoryAccessUnverifiedError);

    vi.stubGlobal("fetch", vi.fn().mockImplementation(async () => json({ data: null, errors: [{ message: "x" }] })));
    await expect(fetchWorkspaceIssues("r", null, signal)).rejects.toThrow("Could not load issues");
    await expect(fetchWorkspaceIssue("r", 1, signal)).rejects.toThrow("Could not load the issue");
  });

  it("calls REST endpoints and maps failures to IssueWriteError", async () => {
    const fetch = vi.fn().mockImplementation(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/assignees")) return json({ assignees: ["ada"] });
      if (url.endsWith("/write-operations")) return json({ operations: null });
      return json({ ok: true });
    });
    vi.stubGlobal("fetch", fetch);
    expect(await fetchIssueCapabilities("r")).toEqual({ ok: true });
    expect(await fetchAssignableUsers("r")).toEqual(["ada"]);
    expect(await fetchWriteOperations("r")).toEqual([]);
    expect(await fetchWriteOperation(5)).toEqual({ ok: true });
    expect(await fetchStatusLabels("r")).toEqual({ ok: true });
    expect(await submitIssueCreate("r", "k", { title: "t" })).toEqual({ ok: true });
    expect(await submitIssueUpdate("r", 2, "k", { state: "closed" })).toEqual({ ok: true });
    expect(await enableStatusLabels("r", "k")).toEqual({ ok: true });
    expect(await recheckWriteOperation(5, 3)).toEqual({ ok: true });
    expect(await recheckWriteOperation(5)).toEqual({ ok: true });
    await disableStatusLabels("r");
    const post = fetch.mock.calls.find(([u]) => String(u).endsWith("/issues"))!;
    expect(new Headers(post[1].headers).get("Idempotency-Key")).toBe("k");

    vi.stubGlobal("fetch", vi.fn().mockImplementation(async () => json({ error: "bad" }, 500)));
    for (const call of [
      () => fetchIssueCapabilities("r"), () => fetchAssignableUsers("r"), () => fetchWriteOperations("r"),
      () => fetchWriteOperation(1), () => fetchStatusLabels("r"), () => disableStatusLabels("r"),
      () => submitIssueCreate("r", "k", { title: "t" }), () => recheckWriteOperation(1),
    ]) await expect(call()).rejects.toBeInstanceOf(IssueWriteError);

    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("offline")));
    await expect(submitIssueCreate("r", "k", { title: "t" })).rejects.toMatchObject({ kind: "transport" });
    await expect(disableStatusLabels("r")).rejects.toMatchObject({ kind: "transport" });
    await expect(recheckWriteOperation(1)).rejects.toMatchObject({ kind: "transport" });
  });
});
