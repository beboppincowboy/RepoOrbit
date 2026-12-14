import "@testing-library/jest-dom/vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { BoardIssue } from "@/features/board/api";
import { TaskDrawer } from "@/features/board/components/task-drawer";
import type { BoardCard } from "@/features/board/model";
import { fetchIssueDelivery, type IssueDelivery } from "@/features/issues/api";

vi.mock("@tanstack/react-router", () => ({ Link: ({ children }: { children: ReactNode }) => <a href="#history">{children}</a> }));
vi.mock("@/features/issues/api", () => ({ fetchIssueDelivery: vi.fn() }));
const fetchDelivery = vi.mocked(fetchIssueDelivery);

afterEach(() => { cleanup(); fetchDelivery.mockReset(); });

const issue: BoardIssue = { number: 7, title: "Fix login", url: "https://github.com/o/r/issues/7", state: "open", updatedAt: "", authorLogin: null, labels: ["bug"], assignees: ["ada"], status: "todo", multipleStatus: false };
const card = (o: Partial<BoardCard>) => ({ version: 1, number: 7, snapshot: { status: "todo", assignees: ["ada"] }, target: { status: "done", assigneesAdd: [], assigneesRemove: [] }, phase: "staged", request: null, operationId: null, ...o }) as unknown as BoardCard;
const delivery: IssueDelivery = {
  issueNumber: 7,
  actionsCoverage: { covered: true, reason: null },
  deploymentsCoverage: { covered: true, reason: null },
  deploymentUnavailable: false,
  pullRequests: [{
    number: 12, title: "Fix it", state: "open", url: "https://github.com/o/r/pull/12", reviewState: null, headSha: "",
    checks: [
      { runId: "r1", workflowName: "CI", status: "completed", conclusion: "failure", htmlUrl: "", updatedAt: "", failingJobName: "test", failingJobUrl: "https://github.com/o/r/actions/runs/1/job/2" },
      { runId: "r2", workflowName: "Lint", status: "completed", conclusion: "success", htmlUrl: "", updatedAt: "", failingJobName: null, failingJobUrl: null },
    ],
    deployments: [{ id: "d1", environment: "prod", sha: "", ref: "", state: "success", description: "", htmlUrl: "", createdAt: "", updatedAt: "" }],
  }],
} as unknown as IssueDelivery;

function drawer(over: Partial<Parameters<typeof TaskDrawer>[0]> = {}) {
  const props = { issueNumber: 7, repositoryId: "repo", viewerKey: "v", issue, card: undefined, github: "https://github.com/o/r", assignable: ["bob"], blocked: null, sideEffects: [], recoveryBlocked: null, busy: false, onRecover: vi.fn().mockResolvedValue("Still unknown"), onStage: vi.fn(), onDiscard: vi.fn(), onClose: vi.fn(), onOpenRun: vi.fn(), ...over };
  render(<QueryClientProvider client={new QueryClient()}><TaskDrawer {...props} /></QueryClientProvider>);
  return props;
}

describe("TaskDrawer", () => {
  it("stages status, assignee and close changes for an unstaged issue", async () => {
    fetchDelivery.mockResolvedValue(null);
    const p = drawer();
    expect(screen.getByText("bug")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("radio", { name: "In Review" }));
    expect(p.onStage).toHaveBeenLastCalledWith({ status: "in_review", assigneesAdd: [], assigneesRemove: [] });
    fireEvent.click(screen.getByRole("checkbox", { name: "bob" }));
    expect(p.onStage).toHaveBeenLastCalledWith({ status: "todo", assigneesAdd: ["bob"], assigneesRemove: [] });
    fireEvent.click(screen.getByRole("checkbox", { name: "ada" }));
    expect(p.onStage).toHaveBeenLastCalledWith({ status: "todo", assigneesAdd: [], assigneesRemove: ["ada"] });
    fireEvent.click(screen.getByRole("button", { name: "Close issue" }));
    expect(p.onStage).toHaveBeenLastCalledWith({ status: "done", assigneesAdd: [], assigneesRemove: [] });
    expect(await screen.findByText("Delivery lifecycle is not available for this issue.")).toBeInTheDocument();
  });

  it("shows a missing issue and a blocked board", async () => {
    fetchDelivery.mockRejectedValue(new Error("down"));
    drawer({ issue: undefined });
    expect(screen.getByText("Issue not on the Board")).toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent("unavailable right now");
  });

  it("renders delivery checks, failing job links and deployments", async () => {
    fetchDelivery.mockResolvedValue(delivery);
    const p = drawer({ blocked: "Read only" });
    expect(screen.getByText("Read only")).toHaveAttribute("role", "status");
    expect(screen.getByRole("radio", { name: "Todo" })).toBeDisabled();
    expect(await screen.findByText("PR #12")).toBeInTheDocument();
    expect(screen.getByText("Review history importing")).toBeInTheDocument();
    expect(screen.getByText("Failing job:")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "View logs on GitHub ↗" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Open run detail" }));
    expect(p.onOpenRun).toHaveBeenCalledWith("r1");
    expect(screen.getByRole("list", { name: "Deployments for PR #12" })).toHaveTextContent("prod");
  });

  it("notes denied Actions access and unavailable deployments", async () => {
    fetchDelivery.mockResolvedValue({ ...delivery, actionsCoverage: { covered: false, reason: "permission_denied" }, deploymentUnavailable: true, deploymentsCoverage: { covered: false, reason: "permission_denied" }, pullRequests: [] } as unknown as IssueDelivery);
    drawer();
    expect(await screen.findByText(/missing GitHub Actions read permission/)).toBeInTheDocument();
    expect(screen.getByText("No confirmed GitHub-linked pull requests.")).toBeInTheDocument();
    expect(screen.getByText(/Deployments read permission is not granted/)).toBeInTheDocument();
  });

  it("shows a staged card and discards it", () => {
    fetchDelivery.mockResolvedValue(null);
    const p = drawer({ card: card({}), sideEffects: ["Closes the issue"] });
    expect(screen.getByText("Staged: Todo → Done")).toBeInTheDocument();
    expect(screen.getByText("Closes the issue")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Reopen issue" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Discard" }));
    expect(p.onDiscard).toHaveBeenCalled();
  });

  it("restages a failed card", () => {
    fetchDelivery.mockResolvedValue(null);
    const c = card({ phase: "failed" });
    const p = drawer({ card: c });
    expect(screen.getByText(/The save failed/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Stage again" }));
    expect(p.onStage).toHaveBeenCalledWith(c.target);
  });

  it("rechecks an unknown card and shows the recovery error", async () => {
    fetchDelivery.mockResolvedValue(null);
    const p = drawer({ card: card({ phase: "unknown", operationId: 5, target: { status: "todo", assigneesAdd: ["bob"], assigneesRemove: [] } }), recoveryBlocked: "Wait" });
    expect(screen.getByText("Staged assignee change")).toBeInTheDocument();
    expect(screen.getByText(/Recheck reads the issue again/)).toBeInTheDocument();
    expect(screen.getByText("Write history")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Recheck" })).toBeDisabled();
    cleanup();
    drawer({ card: card({ phase: "unknown", operationId: 5 }), onRecover: p.onRecover });
    fireEvent.click(screen.getByRole("button", { name: "Recheck" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Still unknown");
  });

  it("explains an unknown card that cannot be checked", () => {
    fetchDelivery.mockResolvedValue(null);
    drawer({ card: card({ phase: "unknown" }) });
    expect(screen.getByText(/can't be checked from here/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Discard" })).toBeDisabled();
  });
});
