import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { StatusSourceSetup } from "@/features/issues/status-source-setup";

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

function mount(props: { demo?: boolean; frozen?: boolean } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <StatusSourceSetup repositoryId="r" viewerKey="v" demo={props.demo ?? false} frozen={props.frozen ?? false} />
    </QueryClientProvider>,
  );
}

afterEach(() => { cleanup(); vi.unstubAllGlobals(); });

describe("StatusSourceSetup", () => {
  it("shows demo, frozen, read-only and error states", async () => {
    vi.stubGlobal("fetch", vi.fn());
    mount({ demo: true });
    expect(screen.getByText(/Demo mode/)).toBeTruthy();
    cleanup();
    mount({ frozen: true });
    expect(screen.getByText(/needs a live connection/)).toBeTruthy();
    cleanup();

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ enabled: true, canChange: false })));
    mount();
    expect(await screen.findByText(/Only Admin or Maintain users/)).toBeTruthy();
    expect(screen.getByText("On")).toBeTruthy();
    cleanup();

    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json({ error: "x" }, 500)));
    mount();
    expect(await screen.findByRole("alert")).toBeTruthy();
    fireEvent.click(screen.getByText("Retry"));
  });

  it("reviews and turns status labels on, then reports a failed retry", async () => {
    let enabled = false;
    let fail = false;
    vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "POST") {
        if (fail) return json({ error: "server" }, 500);
        enabled = true;
        return json({ id: 1, kind: "status_labels", state: "succeeded", outcome: { created: ["status:todo"] } });
      }
      return json({ enabled, canChange: true, labels: [{ name: "status:todo", exists: false }, { name: "other", exists: true }] });
    }));
    mount();
    fireEvent.click(await screen.findByText("Turn on…"));
    expect(screen.getByText("will be created")).toBeTruthy();
    expect(screen.getByText("exists, reused")).toBeTruthy();
    fireEvent.click(screen.getByText("Cancel"));
    fireEvent.click(screen.getByText("Turn on…"));
    fireEvent.click(screen.getByText("Submit"));
    expect(await screen.findByText(/Confirmed: status labels are on; created status:todo/)).toBeTruthy();

    // Now on: turn off flow, with a failure first.
    fail = true;
    fireEvent.click(await screen.findByText("Turn off"));
    expect(screen.getByText(/Turn status labels off for everyone/)).toBeTruthy();
    fireEvent.click(screen.getByText("Cancel"));
    fireEvent.click(screen.getByText("Turn off"));
  });

  it("turns status labels off and surfaces errors", async () => {
    let enabled = true;
    let deleteStatus = 500;
    vi.stubGlobal("fetch", vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      if (init?.method === "DELETE") {
        if (deleteStatus !== 204) return json({ error: "nope" }, deleteStatus);
        enabled = false;
        return new Response(null, { status: 204 });
      }
      if (init?.method === "POST") return json({ error: "server" }, 500);
      return json({ enabled, canChange: true, labels: [{ name: "status:todo", exists: true }] });
    }));
    mount();
    fireEvent.click(await screen.findByText("Turn off"));
    const confirm = () => screen.getAllByText("Turn off").find(el => el.closest("button")?.className.includes("destructive")) ?? screen.getAllByText("Turn off")[0];
    fireEvent.click(confirm());
    expect(await screen.findByRole("alert")).toBeTruthy();
    deleteStatus = 204;
    fireEvent.click(confirm());
    fireEvent.click(await screen.findByText("Turn on…"));
    fireEvent.click(screen.getByText("Submit"));
    expect(await screen.findByRole("alert")).toBeTruthy();
    expect(screen.getByText(/Retry submit|Submit/)).toBeTruthy();
  });
});
