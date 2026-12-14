import "@testing-library/jest-dom/vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import { fetchWorkspacePullRequests, type WorkspacePullRequest } from "@/features/analytics/api";
import { LineChart } from "@/features/analytics/components/line-chart";
import { PullRequests } from "@/features/analytics/components/pull-requests";

vi.mock("@/features/analytics/api", async importOriginal => ({ ...await importOriginal<object>(), fetchWorkspacePullRequests: vi.fn() }));

const pull = (number: number, reviewState: WorkspacePullRequest["reviewState"]): WorkspacePullRequest => ({
  id: `p${number}`, number, title: `PR ${number}`, state: "open", url: "", createdAt: "2026-01-02T00:00:00Z", mergedAt: null, reviewState, author: { login: "ada", type: "User" },
});

function renderPulls() {
  const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={qc}><PullRequests id="r1" viewer="v" github="https://github.com/a/b" /></QueryClientProvider>);
}

afterEach(cleanup);

describe("PullRequests", () => {
  it("lists pages of pull requests and loads more", async () => {
    vi.mocked(fetchWorkspacePullRequests)
      .mockResolvedValueOnce({ nodes: [pull(1, "approved")], hasNextPage: true, endCursor: "c1" } as never)
      .mockResolvedValueOnce({ nodes: [pull(2, null)], hasNextPage: false, endCursor: null } as never);
    renderPulls();
    expect(await screen.findByText("PR 1")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "#1" })).toHaveAttribute("href", "https://github.com/a/b/pull/1");
    fireEvent.click(screen.getByRole("button", { name: "Load more pull requests" }));
    expect(await screen.findByText("Review history importing")).toBeInTheDocument();
    expect(vi.mocked(fetchWorkspacePullRequests).mock.calls[1][1]).toBe("c1");
  });

  it("shows empty and error states", async () => {
    vi.mocked(fetchWorkspacePullRequests).mockResolvedValueOnce({ nodes: [], hasNextPage: false, endCursor: null } as never);
    renderPulls();
    expect(await screen.findByText("No imported pull requests.")).toBeInTheDocument();
    cleanup();
    vi.mocked(fetchWorkspacePullRequests).mockRejectedValueOnce(new Error("nope"));
    renderPulls();
    expect(await screen.findByRole("alert")).toHaveTextContent("nope");
  });
});

describe("LineChart", () => {
  beforeAll(() => {
    vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
    vi.stubGlobal("matchMedia", () => ({ addEventListener() {}, removeEventListener() {} }));
  });

  it("hatches uncovered leading days and reads a day on hover", () => {
    const days = ["2026-01-01", "2026-01-02", "2026-01-03"];
    render(<LineChart days={days} series={[{ name: "PRs", unit: "PRs", color: "--primary", values: [null, 2, 3] }]} />);
    expect(screen.getByTestId("chart-hatch")).toHaveStyle({ width: `${100 / 3}%` });
    expect(screen.getByRole("img", { name: "PRs per day" })).toBeInTheDocument();
    fireEvent.mouseEnter(screen.getByRole("button", { name: "Jan 2" }));
    expect(screen.getByText(/· 2 PRs/)).toBeInTheDocument();
    fireEvent.focus(screen.getByRole("button", { name: "Jan 1" }));
    expect(screen.getByText("not imported yet")).toBeInTheDocument();
    fireEvent.blur(screen.getByRole("button", { name: "Jan 1" }));
    expect(screen.getByText("Hover or focus the chart to read a day.")).toBeInTheDocument();
  });
});
