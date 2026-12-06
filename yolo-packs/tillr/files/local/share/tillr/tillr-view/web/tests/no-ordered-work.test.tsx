import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { App } from "../src/App";
import { envelope, snapshotData } from "./fixtures";

class SilentSocket { close() {} }
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); });

const noOrderedWork = {
  idle: true,
  summary: "no ordered work: 2 entries wait on your rulings",
  blocking_entries: 2,
  open_question_links: ["docs/design/operator-decisions-inside-tillr.md#OQ-OD2"],
  blockers: [
    {
      item_id: "item-task-1",
      kind: "open-question",
      ref: "docs/design/operator-decisions-inside-tillr.md#OQ-OD2",
      title: "Empty queue behavior",
      reason: "needs owner ruling",
      mover: "owner; answer docs/design/operator-decisions-inside-tillr.md#OQ-OD2",
    },
    {
      item_id: "item-task-2",
      kind: "owner-hold",
      reason: "obstacle-owner: choose A or B",
      mover: "owner; obstacle-owner: choose A or B",
    },
  ],
};

function mount(hash: string) {
  window.history.replaceState(null, "", hash);
  vi.stubGlobal("WebSocket", SilentSocket);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    switch (new URL(String(input), "http://localhost").pathname) {
      case "/api/v1/lanes": return new Response(JSON.stringify(envelope([])));
      case "/api/v1/snapshot": return new Response(JSON.stringify({
        ...envelope(snapshotData),
        snapshot: { ...snapshotData, vantage_base_url: "https://vantage.example" },
      }));
      case "/api/v1/passes": return new Response(JSON.stringify(envelope([])));
      case "/api/v1/why": return new Response(JSON.stringify(envelope({
        rows: [
          { item_id: "item-task-1", class: "needs you", where: "queue", why: "waits on OQ-OD2", mover: "owner; answer docs/design/operator-decisions-inside-tillr.md#OQ-OD2", since: "today", class_source: "pass", place: 1 },
          { item_id: "item-task-2", class: "needs you", where: "queue", why: "obstacle-owner: choose A or B", mover: "owner; obstacle-owner: choose A or B", since: "today", class_source: "pass", place: 2 },
        ],
        no_ordered_work: noOrderedWork,
        summary: {},
      })));
      default: throw new Error(`Unexpected route: ${input}`);
    }
  }));
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><App /></QueryClientProvider>);
}

test("Queue renders the no-ordered-work banner with links to blocking open questions and owner holds", async () => {
  mount("/queue");
  const banner = await screen.findByTestId("no-ordered-work");
  expect(within(banner).getByText("no ordered work: 2 entries wait on your rulings")).toBeTruthy();
  expect(within(banner).getByRole("link", { name: "OQ-OD2" }).getAttribute("href")).toContain("OQ-OD2");
  expect(within(banner).getByRole("link", { name: "item-task-1" }).getAttribute("href")).toBe("/item/item-task-1");
  expect(within(banner).getByRole("link", { name: "item-task-2" }).getAttribute("href")).toBe("/item/item-task-2");
});

test("Items renders the no-ordered-work banner", async () => {
  mount("/items");
  const banner = await screen.findByTestId("no-ordered-work");
  expect(within(banner).getByText("no ordered work: 2 entries wait on your rulings")).toBeTruthy();
});
