import { afterEach, describe, expect, it, vi } from "vitest";
import type { CrossRepositoryOverview } from "@/features/analytics/api";
import { coverageReason } from "@/features/analytics/components/coverage-reason";
import { filterAggregateByVisibility } from "@/features/analytics/filter-aggregate";
import { ago, duration, list, plural } from "@/features/analytics/format";
import type { RepositoryAccessOutcome } from "@/features/repositories/access-store";

function makeAggregate(): CrossRepositoryOverview {
  const covered = { covered: true, reason: null, through: "2026-11-17T08:00:00Z" };
  return {
    days: 30,
    windowStart: "2026-10-18T00:00:00Z",
    now: "2026-11-17T08:00:00Z",
    repositoriesCounted: 2,
    repositoriesSyncing: 0,
    withheld: 0,
    retryAt: null,
    openIssues: { value: 10, coverage: covered },
    reviewBacklog: { value: 4, coverage: covered },
    failingWorkflows: { value: 1, coverage: covered },
    buildSuccessRate: { rate: 0.9, numerator: 9, denominator: 10, coverage: covered },
    needsAttention: [
      { kind: "stale_issue", repositoryId: "r1", fullName: "o/r1", number: 1, title: "A", url: "https://github.com/o/r1/issues/1", since: "2026-11-10T00:00:00Z", runId: null },
      { kind: "stale_issue", repositoryId: "r2", fullName: "o/r2", number: 2, title: "B", url: "https://github.com/o/r2/issues/2", since: "2026-11-10T00:00:00Z", runId: null },
    ],
    assignedToMe: [
      { repositoryId: "r1", fullName: "o/r1", number: 1, title: "A", url: "https://github.com/o/r1/issues/1", updatedAt: "2026-11-10T00:00:00Z", status: null },
      { repositoryId: "r2", fullName: "o/r2", number: 2, title: "B", url: "https://github.com/o/r2/issues/2", updatedAt: "2026-11-10T00:00:00Z", status: null },
    ],
    daily: [{ day: "2026-11-16", issuesOpened: 3, pullRequestsMerged: 2 }],
  };
}

describe("filterAggregateByVisibility", () => {
  it("returns the same aggregate object when no repository was rejected after read start", () => {
    const agg = makeAggregate();
    const visibility = new Map<string, RepositoryAccessOutcome>([["r1", { status: "verified", seq: 1 }]]);
    expect(filterAggregateByVisibility(agg, 5, visibility)).toBe(agg);
  });

  it("withholds totals, daily points, and rejected repo rows on newer rejection", () => {
    const agg = makeAggregate();
    const visibility = new Map<string, RepositoryAccessOutcome>([["r1", { status: "denied", seq: 10 }]]);

    const filtered = filterAggregateByVisibility(agg, 5, visibility);
    expect(filtered).not.toBe(agg);
    expect(filtered.openIssues).toEqual({ value: null, coverage: { covered: false, reason: "access_changed", through: null } });
    expect(filtered.reviewBacklog.value).toBeNull();
    expect(filtered.needsAttention.map(i => i.repositoryId)).toEqual(["r2"]);
    expect(filtered.assignedToMe.map(i => i.repositoryId)).toEqual(["r2"]);
    expect(filtered.daily).toEqual([{ day: "2026-11-16", issuesOpened: null, pullRequestsMerged: null }]);
  });
});

describe("analytics format helpers", () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it("formats relative timestamps with ago", () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-11-17T12:00:00Z"));
    expect(ago("2026-11-17T11:45:00Z")).toBe("15m ago");
    expect(ago("2026-11-17T09:00:00Z")).toBe("3h ago");
    expect(ago("2026-11-15T12:00:00Z")).toBe("2d ago");
  });

  it("formats durations across ranges", () => {
    expect(duration(null)).toBeNull();
    expect(duration(900)).toBe("15m");
    expect(duration(5400)).toBe("1.5h");
    expect(duration(12 * 3600)).toBe("12h");
    expect(duration(72 * 3600)).toBe("3.0d");
  });

  it("formats lists and plurals", () => {
    expect(list([])).toBe("");
    expect(list(["a"])).toBe("a");
    expect(list(["a", "b"])).toBe("a and b");
    expect(list(["a", "b", "c"])).toBe("a, b and c");
    expect(plural(1)).toBe("repository");
    expect(plural(0)).toBe("repositories");
    expect(plural(3)).toBe("repositories");
  });
});

describe("coverageReason", () => {
  it("maps known and fallback coverage reasons", () => {
    expect(coverageReason({ covered: false, reason: "not_synchronized", through: null })[0]).toBe("Awaiting data");
    expect(coverageReason({ covered: false, reason: "window_before_boundary", through: null })[0]).toContain("predates");
    expect(coverageReason({ covered: false, reason: "historical_gap", through: null })[0]).toContain("incomplete");
    expect(coverageReason({ covered: false, reason: "children_incomplete", through: null })[0]).toContain("importing");
    expect(coverageReason({ covered: false, reason: null, through: null })).toEqual(["Coverage incomplete", "text-warning"]);
  });
});
