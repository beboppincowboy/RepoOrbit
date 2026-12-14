import { describe, expect, it } from "vitest";
import { matchesListSearch, validateListSearch } from "@/features/repositories/list-search";

describe("list-search", () => {
  it("validates query and view search params", () => {
    expect(validateListSearch({ q: " orbit ", view: "selected" })).toEqual({ q: " orbit ", view: "selected" });
    expect(validateListSearch({ q: "   ", view: "all" })).toEqual({ q: undefined, view: undefined });
    expect(validateListSearch({ q: 123, view: null })).toEqual({ q: undefined, view: undefined });
  });

  it("matches repositories by fullName or description case-insensitively", () => {
    const repo = { fullName: "acme/RepoOrbit", description: "Analytics dashboard" };
    expect(matchesListSearch(repo, undefined)).toBe(true);
    expect(matchesListSearch(repo, "repoorbit")).toBe(true);
    expect(matchesListSearch(repo, "DASHBOARD")).toBe(true);
    expect(matchesListSearch(repo, "nonexistent")).toBe(false);
  });
});
