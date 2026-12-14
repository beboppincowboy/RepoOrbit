import type { ReactNode } from "react";
import "@testing-library/jest-dom/vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AssignedIssue, AttentionItem, RepositoryOverview } from "@/features/analytics/api";
import { AssignedToMeList } from "@/features/analytics/components/assigned-to-me";
import { Banner } from "@/features/analytics/components/banner";
import { Contributors } from "@/features/analytics/components/contributors";
import { NeedsAttentionList } from "@/features/analytics/components/needs-attention";
import { RepositoryUnavailable } from "@/features/analytics/components/repository-unavailable";
import { SnapshotBanner } from "@/features/analytics/components/snapshot-banner";
import { RateStat, Stat } from "@/features/analytics/components/stat";
import { Timeline, actor, entryHref, entryLabel } from "@/features/analytics/components/timeline";
import { WithheldNote } from "@/features/analytics/components/withheld-note";
import type { ActivityResourceStatus } from "@/features/repositories/api";

vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, className }: { children: ReactNode; className?: string }) => <a className={className}>{children}</a>,
}));

afterEach(cleanup);

const covered = { covered: true, reason: null, through: null };
const uncovered = (reason: string) => ({ covered: false, reason, through: null });
const stream = (over: Partial<ActivityResourceStatus> = {}): ActivityResourceStatus => ({
  phase: "current", boundary: "2026-01-01T00:00:00Z", catchupThrough: null, lastSuccessAt: null, failureCode: null, jobState: "idle", nextAttemptAt: null, ...over,
});

function overview(over: Partial<RepositoryOverview> = {}): RepositoryOverview {
  return {
    fullName: "acme/app", private: false, syncState: "awaiting-sync",
    activity: { synchronized: true, message: "", issues: stream(), pullRequests: stream(), releases: null, reviews: null, comments: null, issueEvents: null, futureResources: [], archived: false },
    openIssues: { value: 3, coverage: covered }, staleOpenIssues: { value: 0, coverage: covered },
    pullRequestsMerged: { value: 2, coverage: covered }, openPullRequests: { value: 1, coverage: covered },
    firstResponseTime: { seconds: 60, sampleSize: 1, coverage: covered }, issuesWithoutResponse: { value: 0 },
    mergeTime: { seconds: 60, sampleSize: 1, coverage: covered }, eventsCoveredFrom: "2026-01-01T00:00:00Z", windowStart: "2026-01-01T00:00:00Z",
    activeBotContributors: { value: 0, coverage: covered }, contributorsCoverage: covered, contributors: [], timeline: [], daily: [],
    ...over,
  };
}
const allUncovered = (reason: string) => ({
  firstResponseTime: { seconds: null, sampleSize: null, coverage: uncovered(reason) },
  mergeTime: { seconds: null, sampleSize: null, coverage: uncovered(reason) },
  openIssues: { value: null, coverage: uncovered(reason) },
  pullRequestsMerged: { value: null, coverage: uncovered(reason) },
  contributorsCoverage: uncovered(reason),
});
const noSync = { syncState: "awaiting-sync" as const };

describe("Banner", () => {
  it("renders nothing for a fully covered synced overview", () => {
    const { container } = render(<Banner overview={overview()} display="synced" sync={noSync} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("reports rate limiting with last good data and the next retry", () => {
    const o = overview({ activity: { ...overview().activity, issues: stream({ lastSuccessAt: "2026-01-02T00:00:00Z", failureCode: "rate_limited", nextAttemptAt: "2026-01-03T10:00:00Z" }) } });
    render(<Banner overview={o} display="rate-limited" sync={noSync} />);
    expect(screen.getByRole("status")).toHaveTextContent(/Rate limited\. Showing the last good data from .*; next retry/);
  });

  it("says no import finished when rate limited without data", () => {
    render(<Banner overview={overview(allUncovered("not_synchronized"))} display="rate-limited" sync={noSync} />);
    expect(screen.getByRole("status")).toHaveTextContent("Rate limited. No import has finished yet.");
  });

  it("names running streams while syncing", () => {
    const o = overview({ activity: { ...overview().activity, issues: stream({ jobState: "running" }) } });
    render(<Banner overview={o} display="syncing" sync={noSync} />);
    expect(screen.getByRole("status")).toHaveTextContent("Syncing issues. Figures update as data arrives.");
  });

  it("lists failures when sync stopped", () => {
    const o = overview({ activity: { ...overview().activity, pullRequests: stream({ jobState: "dead" }), comments: { complete: false, pendingChildren: 0, lastSuccessAt: null, failureCode: "access_denied", nextAttemptAt: null } } });
    render(<Banner overview={o} display="stopped" sync={{ syncState: "awaiting-sync", metadataStatus: { state: "paused", failureCode: null } as never }} />);
    expect(screen.getByRole("status")).toHaveTextContent("Sync needs attention. pull requests (dead), comments (access denied), metadata (paused).");
  });

  it("falls back to an access message when nothing failed", () => {
    render(<Banner overview={overview()} display="access-unverified" sync={noSync} />);
    expect(screen.getByRole("status")).toHaveTextContent("GitHub access could not be verified for sync.");
  });

  it("explains unselected repositories and first imports", () => {
    const { unmount } = render(<Banner overview={overview()} display="not-synchronized" sync={noSync} />);
    expect(screen.getByRole("status")).toHaveTextContent("not selected for sync");
    unmount();
    render(<Banner overview={overview(allUncovered("not_synchronized"))} display="partial" sync={noSync} />);
    expect(screen.getByRole("status")).toHaveTextContent("First import is in progress");
  });

  it("describes partial coverage reasons", () => {
    const o = overview({
      openIssues: { value: null, coverage: uncovered("children_incomplete") },
      mergeTime: { seconds: null, sampleSize: null, coverage: uncovered("historical_gap") },
      activity: { ...overview().activity, reviews: { complete: false, pendingChildren: 4, lastSuccessAt: null, failureCode: null, nextAttemptAt: null } },
    });
    render(<Banner overview={o} display="partial" sync={noSync} />);
    const text = screen.getByRole("status").textContent ?? "";
    expect(text).toContain("Partial coverage.");
    expect(text).toContain("Issue events before");
    expect(text).toContain("(4 pull requests pending)");
  });
});

describe("Contributors", () => {
  it("lists humans alphabetically and bots separately", () => {
    const o = overview({ contributors: [
      { login: "zed", isBot: false, pullRequestsOpened: 1, reviewsSubmitted: 2, commentsCreated: 3 },
      { login: "ada", isBot: false, pullRequestsOpened: 4, reviewsSubmitted: 0, commentsCreated: 0 },
      { login: "dependabot", isBot: true, pullRequestsOpened: 5, reviewsSubmitted: 1, commentsCreated: 0 },
    ] });
    render(<Contributors overview={o} days={30} />);
    const rows = screen.getAllByRole("listitem");
    expect(rows[0]).toHaveTextContent("ada");
    expect(rows[1]).toHaveTextContent("1 PRs · 2 rev · 3 cmt");
    expect(screen.getByText(/Bots counted separately: dependabot 5 PRs · 1 rev/)).toBeInTheDocument();
  });

  it("shows coverage reason or empty states", () => {
    const { unmount } = render(<Contributors overview={overview({ contributorsCoverage: uncovered("not_synchronized") })} days={7} />);
    expect(screen.getByText("— · Awaiting data")).toBeInTheDocument();
    unmount();
    render(<Contributors overview={overview({ activeBotContributors: { value: 2, coverage: covered } })} days={7} />);
    expect(screen.getByText("No contributor activity in this window.")).toBeInTheDocument();
    expect(screen.getByText(/2 active/)).toBeInTheDocument();
  });
});

describe("Timeline", () => {
  const entry = (kind: string, number: number | null, occurredAt = "2026-01-05T00:00:00Z") => ({ url: "", sourceId: number ?? 0, kind, occurredAt, title: "T", number, actor: { login: "ada", isBot: true } });

  it("labels entries and builds GitHub links", () => {
    expect(entryLabel(entry("pull_request_merged", 1))).toBe("PR #1 merged");
    expect(entryLabel(entry("release_published", null))).toBe("T released");
    expect(entryLabel(entry("issue_closed", 2))).toBe("Issue #2 closed");
    expect(entryHref(entry("release_published", null), "https://github.com/a/b")).toBe("https://github.com/a/b/releases");
    expect(entryHref(entry("issue_opened", 3), "https://github.com/a/b")).toBe("https://github.com/a/b/issues/3");
    expect(actor(entry("issue_opened", 3))).toBe("ada · bot");
    expect(actor({ ...entry("issue_opened", 3), actor: null })).toBe("ghost");
  });

  it("inserts a history gap before uncovered events", () => {
    const o = overview({
      windowStart: "2026-01-01T00:00:00Z", eventsCoveredFrom: "2026-01-04T00:00:00Z",
      timeline: [entry("issue_opened", 1, "2026-01-05T00:00:00Z"), entry("pull_request_merged", 2, "2026-01-02T00:00:00Z")],
    });
    render(<Timeline overview={o} github="https://github.com/a/b" />);
    const items = screen.getAllByRole("listitem");
    expect(items).toHaveLength(3);
    expect(items[1]).toHaveTextContent(/History gap · issue events before/);
  });

  it("shows an empty message or a not-recorded gap", () => {
    const { unmount } = render(<Timeline overview={overview()} github="g" />);
    expect(screen.getByText("No activity in this window.")).toBeInTheDocument();
    unmount();
    render(<Timeline overview={overview({ eventsCoveredFrom: null })} github="g" />);
    expect(screen.getByText("History gap · issue events are not recorded yet")).toBeInTheDocument();
  });
});

describe("Stat and RateStat", () => {
  it("shows values or coverage fallbacks", () => {
    render(<>
      <Stat icon={null} metric={{ value: 7, coverage: covered }} label="Open" sub="issues" />
      <Stat icon={null} metric={{ value: null, coverage: uncovered("permission_denied") }} label="Stale" sub="x" warn />
      <RateStat icon={null} metric={{ rate: 0.5, numerator: 1, denominator: 2, coverage: covered }} label="Builds" sub="none" />
      <RateStat icon={null} metric={{ rate: null, numerator: null, denominator: null, coverage: uncovered("mystery") }} label="Deploys" sub="none" />
    </>);
    expect(screen.getByText("7")).toBeInTheDocument();
    expect(screen.getByText("Missing Actions read permission")).toBeInTheDocument();
    expect(screen.getByText("50.0%")).toBeInTheDocument();
    expect(screen.getByText("1 of 2 completed")).toBeInTheDocument();
    expect(screen.getByText("Coverage is incomplete")).toBeInTheDocument();
  });
});

describe("NeedsAttentionList and AssignedToMeList", () => {
  it("renders an empty message", () => {
    render(<><NeedsAttentionList items={[]} days={30} /><AssignedToMeList issues={[]} days={30} /></>);
    expect(screen.getByText("Nothing needs attention right now.")).toBeInTheDocument();
    expect(screen.getByText("No open issues are assigned to you.")).toBeInTheDocument();
  });

  it("renders one row per attention item", () => {
    const base = { repositoryId: "r1", fullName: "acme/app", number: 4, title: "Fix", url: "", since: "2026-01-02T00:00:00Z", runId: null };
    const items: AttentionItem[] = [
      { ...base, kind: "pr_awaiting_review" },
      { ...base, kind: "issue_no_response" },
      { ...base, kind: "stale_issue" },
      { ...base, kind: "failed_workflow_run", runId: "9" },
    ];
    render(<NeedsAttentionList items={items} days={30} />);
    expect(screen.getByText("app · PR #4")).toBeInTheDocument();
    expect(screen.getByText(/No response since Jan 2/)).toBeInTheDocument();
    expect(screen.getByText(/Open, 30\+ days quiet/)).toBeInTheDocument();
    expect(screen.getByText(/Workflow failed Jan 2/)).toBeInTheDocument();
  });

  it("groups assigned issues by status", () => {
    const base = { repositoryId: "r1", fullName: "acme/app", title: "Task", url: "", updatedAt: "" };
    const issues: AssignedIssue[] = [{ ...base, number: 1, status: "todo" }, { ...base, number: 2, status: null }];
    render(<AssignedToMeList issues={issues} days={30} />);
    expect(screen.getByRole("group", { name: /Todo/ })).toHaveTextContent("app · #1");
    expect(screen.getByRole("group", { name: /No status source/ })).toHaveTextContent("app · #2");
  });
});

describe("notes and fallbacks", () => {
  it("WithheldNote renders only when something is hidden", () => {
    const { container, rerender } = render(<WithheldNote withheld={0} retryAt={null} />);
    expect(container).toBeEmptyDOMElement();
    rerender(<WithheldNote withheld={2} retryAt="2026-01-01T00:00:00Z" />);
    expect(screen.getByRole("status")).toHaveTextContent(/2 .* hidden .* retry after/);
  });

  it("SnapshotBanner retries unless rate limited", () => {
    const onRetry = vi.fn();
    const { rerender } = render(<SnapshotBanner savedAt={0} reason="Offline." retryAt="2026-01-01T00:00:00Z" rateLimited={false} retrying={false} onRetry={onRetry} />);
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(onRetry).toHaveBeenCalled();
    expect(screen.getByRole("status")).toHaveTextContent("Retry after");
    rerender(<SnapshotBanner savedAt={0} reason={null} retryAt={null} rateLimited retrying={false} onRetry={onRetry} />);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("RepositoryUnavailable covers loading, unverified, and failed", () => {
    const props = { repositoryName: "acme/app", retryAt: null, rateLimited: false, loading: false, retrying: false, onRetry: vi.fn() };
    const { rerender } = render(<RepositoryUnavailable {...props} unavailable={false} loading />);
    expect(screen.getByText("Loading repository data…")).toBeInTheDocument();
    rerender(<RepositoryUnavailable {...props} unavailable={false} />);
    expect(screen.getByRole("alert")).toHaveTextContent("Repository analytics are unavailable.");
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(props.onRetry).toHaveBeenCalled();
    rerender(<RepositoryUnavailable {...props} unavailable rateLimited retryAt="2026-01-01T10:00:00Z" />);
    expect(screen.getByRole("alert")).toHaveTextContent("GitHub limited access checks");
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });
});
