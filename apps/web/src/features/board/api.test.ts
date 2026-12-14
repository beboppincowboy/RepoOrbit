import { afterEach, describe, expect, it, vi } from "vitest";
import { fetchRepositoryBoard } from "@/features/board/api";

describe("board api", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("returns repositoryBoard payload from guardedGraphql", async () => {
    const board = { statusLabels: true, truncated: false, issues: [] };
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ data: { repositoryBoard: board } }), { status: 200 })));
    await expect(fetchRepositoryBoard("repo-1", [10, 20])).resolves.toEqual(board);
  });
});
