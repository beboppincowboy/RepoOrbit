import { describe, expect, it } from "vitest";
import { cn } from "@/shared/utils/cn";
import {
  deploymentUnavailableNote,
  formatDurationSeconds,
  githubHref,
  isFailedConclusion,
  isGitHubUrl,
  reviewLabels,
  workflowStatusLabel,
  workflowStatusTone,
} from "@/shared/utils/delivery";

describe("cn", () => {
  it("merges conditional and conflicting Tailwind classes", () => {
    const hidden = false;
    expect(cn("px-2 py-1", hidden && "hidden", "px-4")).toBe("py-1 px-4");
  });
});

describe("delivery helpers", () => {
  it("validates GitHub URLs and falls back safely", () => {
    expect(isGitHubUrl("https://github.com/org/repo")).toBe(true);
    expect(isGitHubUrl("http://github.com/org/repo")).toBe(false);
    expect(githubHref("https://github.com/org/repo/issues/1", "/fallback")).toBe("https://github.com/org/repo/issues/1");
    expect(githubHref("javascript:alert(1)", "/fallback")).toBe("/fallback");
  });

  it("formats duration seconds across null, seconds, exact minutes, and mixed minutes", () => {
    expect(formatDurationSeconds(null)).toBe("—");
    expect(formatDurationSeconds(42)).toBe("42s");
    expect(formatDurationSeconds(120)).toBe("2m");
    expect(formatDurationSeconds(125)).toBe("2m 5s");
  });

  it("identifies failed workflow conclusions", () => {
    expect(isFailedConclusion("failure")).toBe(true);
    expect(isFailedConclusion("timed_out")).toBe(true);
    expect(isFailedConclusion("startup_failure")).toBe(true);
    expect(isFailedConclusion("error")).toBe(true);
    expect(isFailedConclusion("cancelled")).toBe(false);
    expect(isFailedConclusion("success")).toBe(false);
  });

  it("returns deployment unavailable explanations by coverage state", () => {
    expect(deploymentUnavailableNote({ covered: false, reason: "permission_denied", through: null })).toContain("permission");
    expect(deploymentUnavailableNote({ covered: false, reason: "not_synchronized", through: null })).toContain("Awaiting GitHub Deployments");
    expect(deploymentUnavailableNote({ covered: true, reason: null, through: "2026-11-17T00:00:00Z" })).toContain("No GitHub Deployment records");
  });

  it("maps workflow status tone and label", () => {
    expect(workflowStatusTone("in_progress", "")).toContain("text-muted-foreground");
    expect(workflowStatusTone("completed", "success")).toContain("text-success");
    expect(workflowStatusTone("completed", "failure")).toContain("text-destructive");
    expect(workflowStatusTone("completed", "cancelled")).toContain("text-muted-foreground");

    expect(workflowStatusLabel("in_progress", "")).toBe("in progress");
    expect(workflowStatusLabel("completed", "timed_out")).toBe("timed_out");
    expect(workflowStatusLabel("completed", "")).toBe("completed");
  });

  it("defines labels for every review state", () => {
    expect(Object.keys(reviewLabels)).toEqual([
      "awaiting_review",
      "commented",
      "approved",
      "changes_requested",
      "merged",
      "closed",
    ]);
  });
});
