import "@testing-library/jest-dom/vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ActivityResourceStatus, ActivityStatus, ChildResourceStatus, MetadataStatus } from "@/features/repositories/api";
import { describeActivity, describeMetadata, RefreshActivityButton, SyncStatus, syncDisplay } from "@/features/repositories/sync-status";

const res = (o: Partial<ActivityResourceStatus> = {}): ActivityResourceStatus => ({ phase: "current", boundary: "", catchupThrough: null, lastSuccessAt: null, failureCode: null, jobState: "idle", nextAttemptAt: null, ...o });
const kid = (o: Partial<ChildResourceStatus> = {}): ChildResourceStatus => ({ complete: true, pendingChildren: 0, lastSuccessAt: null, failureCode: null, nextAttemptAt: null, ...o });
const act = (o: Partial<ActivityStatus> = {}): ActivityStatus => ({ synchronized: false, message: "Syncing activity", issues: null, pullRequests: null, releases: null, reviews: null, comments: null, issueEvents: null, futureResources: [], ...o });
const meta = (o: Partial<MetadataStatus> = {}): MetadataStatus => ({ state: "not-scheduled", lastSuccessAt: null, nextAttemptAt: null, paused: false, failureCode: null, followSuspended: false, ...o });
const T = "2024-01-01T00:00:00Z";
afterEach(cleanup);

describe("describeActivity", () => {
  it("describes each stream state", () => {
    const lines = describeActivity(act({
      synchronized: true,
      issues: res({ phase: "disabled" }),
      pullRequests: res({ jobState: "dead", failureCode: "secret_text" }),
      releases: res({ jobState: "paused", failureCode: "rate_limited" }),
      reviews: kid({ complete: false, pendingChildren: 2, nextAttemptAt: T }),
      comments: kid({ complete: false }),
      issueEvents: { traversal: res({ phase: "backfill", catchupThrough: T, jobState: "queued", nextAttemptAt: T }), historicalGap: true },
    }));
    expect(lines[0]).toBe("All activity streams are synchronized.");
    expect(lines).toContain("Issues: disabled on GitHub.");
    expect(lines.find(l => l.startsWith("Pull requests"))).toContain("(unknown)");
    expect(lines.find(l => l.startsWith("Releases"))).toContain("paused pending authorization. Last attempt failed (rate limited).");
    expect(lines.find(l => l.startsWith("Reviews"))).toContain("2 pull requests pending");
    expect(lines).toContain("Comments: importing.");
    expect(lines.find(l => l.startsWith("Issue events:"))).toMatch(/importing \(backfill through .*\)\..*Next attempt/);
    expect(lines.at(-1)).toContain("permanently unavailable");
  });

  it("describes current and complete streams", () => {
    const lines = describeActivity(act({ issues: res({ lastSuccessAt: T }), pullRequests: res({ phase: "other" }), reviews: kid({ lastSuccessAt: T }), comments: kid({ complete: false, pendingChildren: 1 }) }));
    expect(lines[0]).toMatch(/^Issues: synchronized as of /);
    expect(lines[1]).toBe("Pull requests: importing (in progress).");
    expect(lines[2]).toMatch(/^Reviews: complete as of /);
    expect(lines[3]).toBe("Comments: incomplete, 1 pull request pending.");
  });
});

describe("describeMetadata", () => {
  it.each([
    [meta({ state: "running" }), "Metadata refresh running."],
    [meta({ state: "queued" }), "Metadata refresh queued."],
    [meta({ state: "queued", nextAttemptAt: T }), "Metadata refresh queued for"],
    [meta({ state: "paused" }), "Metadata refresh paused"],
    [meta({ state: "dead" }), "Metadata refresh stopped"],
  ])("leads with the state line", (s, first) => {
    expect(describeMetadata(s)[0]).toContain(first);
  });

  it("adds last refresh, failure and follow lines", () => {
    expect(describeMetadata(meta({ lastSuccessAt: T, failureCode: "upstream_error", followSuspended: true }))).toEqual([
      expect.stringMatching(/^Metadata last refreshed /),
      "Last refresh attempt failed (upstream error).",
      expect.stringContaining("no longer star"),
    ]);
    expect(describeMetadata(meta())).toEqual(["Metadata not refreshed yet."]);
  });
});

describe("syncDisplay", () => {
  it.each([
    [{ syncState: "demo" }, "demo"],
    [{ syncState: "not-synchronized", withheld: 1 }, "access-unverified"],
    [{ syncState: "not-synchronized", metadataStatus: meta({ state: "paused" }) }, "access-unverified"],
    [{ syncState: "not-synchronized", retryAt: T }, "rate-limited"],
    [{ syncState: "not-synchronized", activity: act({ reviews: kid({ failureCode: "rate_limited" }) }) }, "rate-limited"],
    [{ syncState: "not-synchronized", metadataStatus: meta({ state: "dead" }) }, "stopped"],
    [{ syncState: "not-synchronized", activity: act({ issues: res({ jobState: "paused" }) }) }, "stopped"],
    [{ syncState: "not-synchronized", activity: act({ synchronized: true }) }, "synced"],
    [{ syncState: "not-synchronized", activity: act({ issues: res({ phase: "backfill" }) }) }, "partial"],
    [{ syncState: "not-synchronized", activity: act({ comments: kid({ complete: false }) }) }, "partial"],
    [{ syncState: "not-synchronized", metadataStatus: meta({ state: "running" }) }, "syncing"],
    [{ syncState: "awaiting-sync" }, "awaiting"],
    [{ syncState: "not-synchronized" }, "not-synchronized"],
  ] as const)("%j -> %s", (input, want) => {
    expect(syncDisplay(input as Parameters<typeof syncDisplay>[0])).toBe(want);
  });
});

describe("SyncStatus", () => {
  it("renders the badge with metadata and activity lists", () => {
    render(<SyncStatus syncState="not-synchronized" metadataStatus={meta()} activity={act({ issues: res() })} />);
    expect(document.querySelector("[data-sync-state]")?.getAttribute("data-sync-state")).toBe("not-synchronized");
    expect(screen.getByRole("list", { name: "Metadata status" })).toHaveTextContent("Metadata not refreshed yet.");
    expect(screen.getByRole("list", { name: "Activity status" })).toHaveTextContent("Syncing activity");
  });

  it("renders only the badge when compact, hiding the access-unverified label visually", () => {
    render(<SyncStatus compact syncState="not-synchronized" withheld={2} metadataStatus={meta()} />);
    expect(screen.getByText("Access unverified")).toHaveClass("sr-only");
    expect(screen.queryByRole("list")).toBeNull();
  });
});

describe("RefreshActivityButton", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("reports a coalesced refresh and calls onAccepted", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ state: "coalesced" }), { status: 202 })));
    const onAccepted = vi.fn();
    render(<RefreshActivityButton repositoryId="r1" onAccepted={onAccepted} />);
    fireEvent.click(screen.getByRole("button", { name: "Refresh activity" }));
    expect(await screen.findByText(/already queued or running/)).toBeInTheDocument();
    expect(onAccepted).toHaveBeenCalledOnce();
  });

  it("reports an accepted refresh", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("{}", { status: 202 })));
    render(<RefreshActivityButton repositoryId="r1" onAccepted={() => {}} />);
    fireEvent.click(screen.getByRole("button"));
    expect(await screen.findByText("Activity refresh requested.")).toBeInTheDocument();
  });

  it("shows a failure as an alert", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 409 })));
    const onAccepted = vi.fn();
    render(<RefreshActivityButton repositoryId="r1" onAccepted={onAccepted} />);
    fireEvent.click(screen.getByRole("button"));
    expect(await screen.findByRole("alert")).toHaveTextContent("operator must requeue");
    expect(onAccepted).not.toHaveBeenCalled();
    expect(screen.getByRole("button")).toBeEnabled();
  });
});
