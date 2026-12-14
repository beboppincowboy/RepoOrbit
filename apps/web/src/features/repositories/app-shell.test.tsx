import "@testing-library/jest-dom/vitest";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ViewerSession } from "@/features/auth/api";
import * as store from "@/features/repositories/access-store";
import { AppShell } from "@/features/repositories/app-shell";

const navigate = vi.fn();
let pathname = "/";
vi.mock("@tanstack/react-router", () => ({
  Link: ({ children, title }: { children: ReactNode; title?: string }) => <a href="#" title={title}>{children}</a>,
  useNavigate: () => navigate,
  useRouterState: ({ select }: { select: (s: { location: { pathname: string } }) => string }) => select({ location: { pathname } }),
}));
vi.mock("@/features/repositories/access-store", () => ({
  cancelDetailRetries: vi.fn(),
  resetViewerSelection: vi.fn(),
  retryDetailBatch: vi.fn().mockRejectedValue(new Error("no")),
  selectFailedDetailBatches: vi.fn(),
  selectVisibleRows: vi.fn(),
  selectWithheldSummary: vi.fn(),
  useSelectedRepositories: vi.fn(),
  useSelectedRepositoryMetadata: vi.fn(),
  useSelectionVisibility: vi.fn(),
}));

const real: ViewerSession = { mode: "real", user: { login: "ada", demo: false }, csrfToken: "t" } as ViewerSession;
const demo: ViewerSession = { mode: "demo", user: { login: "demo", demo: true }, csrfToken: "t" } as ViewerSession;
const row = (id: string, fullName: string, o: Partial<store.VisibleSelectedRow> = {}) => ({
  repo: { id, fullName, description: "", syncState: "not-synchronized", metadataStatus: null },
  detail: { state: "available", activity: { synchronized: true }, issues: { retryAt: null } },
  availability: "available", displayName: fullName.split("/")[1], canRevealName: true, retryAt: null, ...o,
}) as unknown as store.VisibleSelectedRow;

const fetchNextPage = vi.fn();
function mockStore({ rows = [] as store.VisibleSelectedRow[], limited = false, failed = [] as unknown[], metadata = {} } = {}) {
  vi.mocked(store.useSelectedRepositories).mockReturnValue({ isFetching: false, hasNextPage: true, fetchNextPage } as never);
  vi.mocked(store.useSelectedRepositoryMetadata).mockReturnValue({ isPending: false, isFetching: false, hasNextPage: false, error: null, fetchNextPage, ...metadata } as never);
  vi.mocked(store.useSelectionVisibility).mockReturnValue(new Map() as never);
  vi.mocked(store.selectFailedDetailBatches).mockReturnValue(failed as never);
  vi.mocked(store.selectVisibleRows).mockReturnValue(rows);
  vi.mocked(store.selectWithheldSummary).mockReturnValue({ retryTime: limited ? Date.now() + 5000 : Infinity, limited } as never);
}

function shell(session: ViewerSession, qc = new QueryClient()) {
  return render(<QueryClientProvider client={qc}><AppShell session={session}><p>content</p></AppShell></QueryClientProvider>);
}

beforeEach(() => { pathname = "/"; });
afterEach(() => { cleanup(); vi.unstubAllGlobals(); vi.clearAllMocks(); });

describe("AppShell", () => {
  it("lists selected repositories and jumps to one", () => {
    mockStore({ rows: [row("1", "o/alpha"), row("2", "o/beta", { availability: "unverified", retryAt: "2030-01-01T00:00:00Z" }), row("3", "o/gone", { availability: "denied" })], metadata: { hasNextPage: true } });
    shell(real);
    expect(screen.getByText("Engineering overview")).toBeInTheDocument();
    expect(screen.getByTitle("alpha · Synced")).toBeInTheDocument();
    expect(screen.getByTitle("beta · Access unverified")).toBeInTheDocument();
    expect(screen.queryByText("gone")).toBeNull();
    expect(screen.getByText("content")).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Jump to repository"), { target: { value: "o/alpha" } });
    expect(navigate).toHaveBeenCalledWith(expect.objectContaining({ params: { repositoryId: "1" } }));
    fireEvent.click(screen.getByRole("button", { name: "Load more selected repositories" }));
    expect(fetchNextPage).toHaveBeenCalledTimes(2);
  });

  it("names the current workspace repository and repositories screen", () => {
    mockStore({ rows: [row("1", "o/alpha")] });
    pathname = "/workspace/1";
    shell(real);
    expect(screen.getByText("o /")).toBeInTheDocument();
    cleanup();
    pathname = "/starred";
    shell(real);
    expect(screen.getAllByText("Repositories").length).toBeGreaterThan(0);
  });

  it("shows loading, waiting and retry states", async () => {
    mockStore({ limited: true, failed: [{ repositories: [{ id: "x" }] }], metadata: { isPending: true, hasNextPage: true } });
    const qc = new QueryClient();
    qc.setQueryData(["repositorySnapshot", "real", "ada", "saved-1", 30], { fullName: "o/saved", private: false });
    shell(real, qc);
    expect(screen.getByText("Loading repositories…")).toBeInTheDocument();
    expect(screen.getByText("Waiting for GitHub")).toBeInTheDocument();
    expect(screen.getByTitle("o/saved · Saved data")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Retry details" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not verify repository details.");
  });

  it("shows the demo banner and demo identity without sign out", () => {
    mockStore();
    shell(demo);
    expect(screen.getByText("Demo mode")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Account menu" }));
    expect(screen.getByText("Demo identity")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Sign out" })).toBeNull();
  });

  it("signs out, and reports a failed sign out", async () => {
    mockStore();
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 500 })));
    shell(real);
    const menu = screen.getByRole("button", { name: "Account menu" });
    fireEvent.click(menu);
    expect(menu).toHaveAttribute("aria-expanded", "true");
    fireEvent.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not sign out");
    fireEvent.keyDown(menu, { key: "Escape" });
    fireEvent.error(document.querySelector("img")!);
    await waitFor(() => expect(screen.getByText("AD")).toBeInTheDocument());
  });
});
