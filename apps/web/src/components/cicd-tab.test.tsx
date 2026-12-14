import "@testing-library/jest-dom/vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CicdTab } from "@/components/cicd-tab";
import { fetchRepositoryActions, type RepositoryActions } from "@/features/analytics/api";

vi.mock("@/features/analytics/api", async importOriginal => ({ ...await importOriginal<object>(), fetchRepositoryActions: vi.fn() }));
vi.mock("@/features/analytics/components/line-chart", () => ({ LineChart: () => <div role="img" aria-label="chart" /> }));

const covered = { covered: true, reason: null, through: null };
const median = (seconds: number) => ({ seconds, sampleSize: 4, coverage: covered });
function actions(over: Partial<RepositoryActions> = {}): RepositoryActions {
  return {
    days: 30, windowStart: "2026-01-01T00:00:00Z", now: "2026-01-31T00:00:00Z",
    actionsCoverage: covered, deploymentsCoverage: covered,
    buildSuccessRate: { rate: 0.75, numerator: 3, denominator: 4, coverage: covered },
    failedJobs: { value: 1, coverage: covered }, runningJobs: { value: 2, coverage: covered },
    durationP50: median(60), durationP95: median(120), queueWaitP50: median(5),
    daily: [{ day: "2026-01-01", succeeded: 1, failed: 0 }],
    failuresByWorkflow: [{ workflowId: "w1", workflowName: "CI", failedRuns: 1, totalRuns: 4, latestRunId: "run-9" }],
    recentRuns: [{ id: "run-1", workflowName: "Build", runNumber: 7, headBranch: "main", headSha: "abcdef1234", createdAt: "2026-01-02T00:00:00Z", status: "completed", conclusion: "success" }],
    deployments: [{ id: "d1", environment: "prod", ref: "main", sha: "1234567890", description: "", createdAt: "2026-01-03T00:00:00Z", state: "success", htmlUrl: "" }],
    deploymentUnavailable: false,
    ...over,
  } as RepositoryActions;
}

function renderTab(onSelectRun = vi.fn()) {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={qc}><CicdTab repositoryId="r1" viewerKey="v" days={30} github="https://github.com/a/b" onSelectRun={onSelectRun} /></QueryClientProvider>);
  return onSelectRun;
}

afterEach(cleanup);

describe("CicdTab", () => {
  it("renders KPIs, failures, runs, and deployments and opens runs", async () => {
    vi.mocked(fetchRepositoryActions).mockResolvedValue(actions());
    const onSelectRun = renderTab();
    expect(await screen.findByText("75.0%")).toBeInTheDocument();
    expect(screen.getByText("3 of 4 completed")).toBeInTheDocument();
    expect(screen.getByText("1 failed")).toBeInTheDocument();
    expect(screen.getByText("1 / 4 failed")).toBeInTheDocument();
    expect(screen.getByText(/main · abcdef1/)).toBeInTheDocument();
    expect(screen.getByText(/GitHub Deployment/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "CI" }));
    fireEvent.click(screen.getByRole("button", { name: /Build/ }));
    expect(onSelectRun.mock.calls).toEqual([["run-9"], ["run-1"]]);
  });

  it("explains missing Actions permission and empty sections", async () => {
    const denied = { covered: false, reason: "permission_denied", through: null };
    vi.mocked(fetchRepositoryActions).mockResolvedValue(actions({
      actionsCoverage: denied, buildSuccessRate: { rate: null, numerator: null, denominator: null, coverage: denied },
      failedJobs: { value: null, coverage: denied }, runningJobs: { value: null, coverage: { ...denied, reason: "window_before_boundary" } },
      durationP50: { seconds: null, sampleSize: null, coverage: denied }, queueWaitP50: { seconds: null, sampleSize: null, coverage: { ...denied, reason: null } },
      failuresByWorkflow: [], recentRuns: [], deployments: [], deploymentUnavailable: true,
    }));
    renderTab();
    expect(await screen.findByText(/missing GitHub Actions read permission/)).toBeInTheDocument();
    expect(screen.getAllByText("Permission denied").length).toBeGreaterThan(0);
    expect(screen.getByText("Window predates history")).toBeInTheDocument();
    expect(screen.getByText("Awaiting data")).toBeInTheDocument();
    expect(screen.getByText("No failed workflows in this window.")).toBeInTheDocument();
    expect(screen.getByText("No workflow runs in this window.")).toBeInTheDocument();
    expect(screen.getByText("Deployment data unavailable")).toBeInTheDocument();
  });

  it("notes partial history", async () => {
    vi.mocked(fetchRepositoryActions).mockResolvedValue(actions({ actionsCoverage: { covered: false, reason: "window_before_boundary", through: null } }));
    renderTab();
    expect(await screen.findByText("CI/CD history does not yet cover the full selected window.")).toBeInTheDocument();
  });

  it("shows missing data and errors with retry", async () => {
    vi.mocked(fetchRepositoryActions).mockResolvedValueOnce(null);
    renderTab();
    expect(await screen.findByText("CI/CD data is not available for this repository.")).toBeInTheDocument();
    cleanup();
    vi.mocked(fetchRepositoryActions).mockRejectedValueOnce(new Error("boom")).mockResolvedValueOnce(actions());
    renderTab();
    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("75.0%")).toBeInTheDocument();
  });
});
