import { afterEach, describe, expect, it, vi } from "vitest";
import {
  fetchCrossRepositoryOverview,
  fetchRepositoryActions,
  fetchRepositoryOverview,
  fetchWorkflowRun,
  fetchWorkspacePullRequests,
} from "@/features/analytics/api";
import { RepositoryAccessUnverifiedError } from "@/shared/api/errors";

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status });
}

describe("analytics api", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("fetches repository overview, actions, and workflow run", async () => {
    const signal = new AbortController().signal;
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ data: { repositoryOverview: { fullName: "o/r" } } })));
    await expect(fetchRepositoryOverview("r1", 30, signal)).resolves.toEqual({ fullName: "o/r" });

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ data: { repositoryActions: { days: 7 } } })));
    await expect(fetchRepositoryActions("r1", 7, signal)).resolves.toEqual({ days: 7 });

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ data: { workflowRun: { run: { id: "run-1" }, jobs: [] } } })));
    await expect(fetchWorkflowRun("r1", "run-1", signal)).resolves.toEqual({ run: { id: "run-1" }, jobs: [] });
  });

  it("handles workspace pull requests withheld and error states", async () => {
    const signal = new AbortController().signal;
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ data: { pullRequestEvidence: { nodes: [], withheld: 1, retryAt: "2026-11-17T08:00:00Z", hasNextPage: false, endCursor: null } } })));
    await expect(fetchWorkspacePullRequests("r1", null, signal)).rejects.toBeInstanceOf(RepositoryAccessUnverifiedError);

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ errors: [{ message: "bad" }] })));
    await expect(fetchWorkspacePullRequests("r1", null, signal)).rejects.toThrow("Could not load pull requests");

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ data: { pullRequestEvidence: { nodes: [{ id: "pr1" }], withheld: 0, retryAt: null, hasNextPage: false, endCursor: null } } })));
    await expect(fetchWorkspacePullRequests("r1", null, signal)).resolves.toMatchObject({ nodes: [{ id: "pr1" }] });
  });

  it("handles cross-repository overview access, limit, and success", async () => {
    const signal = new AbortController().signal;
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ errors: [{ extensions: { code: "ACCESS_UNVERIFIED", retryAt: null } }] })));
    await expect(fetchCrossRepositoryOverview(30, signal)).rejects.toBeInstanceOf(RepositoryAccessUnverifiedError);

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ errors: [{ message: "Too many repositories selected", extensions: { code: "OVERVIEW_SELECTION_LIMIT" } }] })));
    await expect(fetchCrossRepositoryOverview(30, signal)).rejects.toThrow("Too many repositories selected");

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ data: { crossRepositoryOverview: null } })));
    await expect(fetchCrossRepositoryOverview(30, signal)).rejects.toThrow("Could not load the overview");

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ data: { crossRepositoryOverview: { days: 30, repositoriesCounted: 2 } } })));
    await expect(fetchCrossRepositoryOverview(30, signal)).resolves.toEqual({ days: 30, repositoriesCounted: 2 });
  });
});
