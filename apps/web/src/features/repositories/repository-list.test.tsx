import "@testing-library/jest-dom/vitest";
import { cleanup, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { RepositoriesHeading, RepositoryCell, SourceTabs, ToolsRow } from "@/features/repositories/repository-list";

vi.mock("@tanstack/react-router", () => ({ Link: ({ to, children }: { to: string; children: ReactNode }) => <a href={to}>{children}</a> }));
afterEach(cleanup);

describe("repository list pieces", () => {
  it("renders the heading, tabs and tools row", () => {
    render(<><RepositoriesHeading>Pick some</RepositoriesHeading><SourceTabs /><ToolsRow><button>Refresh</button></ToolsRow></>);
    expect(screen.getByRole("heading", { name: "Repositories" })).toBeInTheDocument();
    expect(screen.getByText("Pick some")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "My repositories" })).toHaveAttribute("href", "/repositories");
    expect(screen.getByRole("link", { name: "Starred" })).toHaveAttribute("href", "/starred");
    expect(screen.getByRole("button", { name: "Refresh" })).toBeInTheDocument();
  });

  it("renders a private repository cell as a heading", () => {
    render(<RepositoryCell as="h2" fullName="o/r" isPrivate description="A repo" />);
    expect(screen.getByRole("heading", { name: "o/r Private" })).toBeInTheDocument();
    expect(screen.getByText("A repo")).toBeInTheDocument();
  });

  it("omits the private chip and empty description", () => {
    const { container } = render(<RepositoryCell fullName="o/r" isPrivate={false} description="" />);
    expect(screen.queryByText("Private")).toBeNull();
    expect(container.children).toHaveLength(1);
  });
});
