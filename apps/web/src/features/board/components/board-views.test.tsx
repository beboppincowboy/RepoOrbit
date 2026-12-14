import "@testing-library/jest-dom/vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { BoardIssue } from "@/features/board/api";
import { BoardColumns } from "@/features/board/components/board-columns";
import { BoardListTable } from "@/features/board/components/board-list-table";
import type { BoardCard } from "@/features/board/model";

afterEach(cleanup);

const issue = (o: Partial<BoardIssue>): BoardIssue => ({ number: 1, title: "Issue", url: "", state: "open", updatedAt: "", authorLogin: null, labels: [], assignees: [], status: "todo", multipleStatus: false, ...o });
const rows = [
  issue({ number: 1, title: "Fix login", status: "todo", assignees: ["ada"], multipleStatus: true, labels: ["bug"] }),
  issue({ number: 2, title: "Ship it", status: "done", state: "closed" }),
  issue({ number: 3, title: "Moved", status: "backlog" }),
];
const cards = [{ version: 1, number: 3, snapshot: {}, target: { status: "in_review", assigneesAdd: [], assigneesRemove: [] }, phase: "staged", request: null, operationId: null }] as unknown as BoardCard[];

function columns(over: Partial<Parameters<typeof BoardColumns>[0]> = {}) {
  const props = { rows, shown: rows, cards, blocked: null, dragging: undefined, setDragging: vi.fn(), dropTarget: undefined, setDropTarget: vi.fn(), openCapped: true, closedCapped: false, onStage: vi.fn(), onOpenIssue: vi.fn(), ...over };
  render(<BoardColumns {...props} />);
  return props;
}

describe("BoardColumns", () => {
  it("places rows by status or staged target and marks capped counts", () => {
    columns();
    expect(within(screen.getByRole("list", { name: "Todo" })).getByText("Fix login")).toBeInTheDocument();
    expect(within(screen.getByRole("list", { name: "Done" })).getByText("Ship it")).toBeInTheDocument();
    expect(within(screen.getByRole("list", { name: "In Review" })).getByText("Moved")).toBeInTheDocument();
    expect(screen.getByText("@ada")).toBeInTheDocument();
    expect(screen.getByText("Multiple status labels")).toBeInTheDocument();
    expect(screen.getByText("Staged · from Backlog")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /^Todo\s*1\+$/ })).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /^Done\s*1$/ })).toBeInTheDocument();
  });

  it("opens an issue from its title", () => {
    const p = columns();
    fireEvent.click(screen.getByRole("button", { name: "Fix login" }));
    expect(p.onOpenIssue).toHaveBeenCalledWith(1);
  });

  it("drags a card into another column and stages it", () => {
    const p = columns();
    const card = document.querySelector('[data-issue-card="1"]')!;
    expect(card).toHaveAttribute("draggable", "true");
    const data = new Map<string, string>();
    const dataTransfer = { setData: (k: string, v: string) => data.set(k, v), getData: (k: string) => data.get(k) ?? "", effectAllowed: "" };
    fireEvent.dragStart(card, { dataTransfer });
    expect(p.setDragging).toHaveBeenCalledWith(rows[0]);
    const done = screen.getByRole("list", { name: "Done" }).closest("section")!;
    fireEvent.dragOver(done, { dataTransfer });
    expect(p.setDropTarget).toHaveBeenCalledWith("done");
    fireEvent.drop(done, { dataTransfer });
    expect(p.onStage).toHaveBeenCalledWith(rows[0], { status: "done", assigneesAdd: [], assigneesRemove: [] });
    fireEvent.dragLeave(done, { relatedTarget: null });
    fireEvent.dragEnd(card);
    expect(p.setDragging).toHaveBeenLastCalledWith(undefined);
  });

  it("highlights the drop target while dragging and refuses drops when blocked", () => {
    const p = columns({ blocked: "Read only", dragging: rows[0], dropTarget: "done" });
    expect(document.querySelector('[data-issue-card="1"]')).toHaveAttribute("draggable", "false");
    expect(screen.getByRole("list", { name: "Done" }).closest("section")).toHaveClass("border-primary");
    fireEvent.dragOver(screen.getByRole("list", { name: "Todo" }).closest("section")!);
    expect(p.setDropTarget).not.toHaveBeenCalled();
  });
});

describe("BoardListTable", () => {
  it("renders rows with status, labels and assignees", () => {
    const onOpenIssue = vi.fn();
    render(<BoardListTable shown={rows} cards={cards} statusLabels onOpenIssue={onOpenIssue} />);
    expect(screen.getByRole("columnheader", { name: "Status" })).toBeInTheDocument();
    expect(screen.getByText("bug")).toBeInTheDocument();
    expect(screen.getAllByText("Unassigned")).toHaveLength(2);
    expect(screen.getByText("Staged · from Backlog")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Ship it" }));
    expect(onOpenIssue).toHaveBeenCalledWith(2);
  });

  it("hides the status column and shows an empty message", () => {
    render(<BoardListTable shown={[]} cards={[]} statusLabels={false} onOpenIssue={() => {}} />);
    expect(screen.queryByRole("columnheader", { name: "Status" })).toBeNull();
    expect(screen.getByText("No issues match.")).toBeInTheDocument();
  });
});
