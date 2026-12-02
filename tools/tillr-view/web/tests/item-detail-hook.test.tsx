import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { ItemPage } from "../src/components/ItemRunPages";
import type { ItemData, ItemDetailHookData } from "../src/models/types";
import { envelope } from "./fixtures";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function renderWithQuery(node: React.ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
}

function makeItem(id: string, title: string): ItemData {
  return {
    item: {
      item_id: id,
      title,
      body_ref: "finding:42",
      design_doc: "",
      allowed_paths: [],
      projected_state: { state: "in-queue", raw_state: "in-queue", waiting_on: [] },
    },
    verdicts: [],
    closed_blockers: [],
    criteria: [],
    blocked_by: [],
    decisions: [],
    attempts: [],
    runs: [],
    owner_decisions: [],
    state_moves: [],
  };
}

function stubItemFetch(
  itemId: string,
  title: string,
  detailHandler: () => Promise<Response> | Response,
) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL) => {
      const path = typeof input === "string" ? input : input instanceof URL ? input.pathname : input.url;
      calls.push(path);
      if (path === `/api/v1/items/${itemId}`) {
        return new Response(JSON.stringify(envelope(makeItem(itemId, title))));
      }
      if (path === `/api/v1/items/${itemId}/doc`) {
        return new Response(
          JSON.stringify({ snapshot: envelope(null).snapshot, error: { code: "no-design-doc", message: "none" } }),
          { status: 404 },
        );
      }
      if (path === `/api/v1/items/${itemId}/detail`) {
        return detailHandler();
      }
      throw new Error(`unexpected fetch: ${path}`);
    }),
  );
  return calls;
}

test("ItemPage fetches /detail independently and renders ok payload", async () => {
  const detail: ItemDetailHookData = {
    status: "ok",
    payload: { summary: "found 2 issues", severity: "high" },
  };
  const calls = stubItemFetch("item-det-1", "Inspect finding", () =>
    new Response(JSON.stringify(envelope(detail))),
  );

  renderWithQuery(<ItemPage id="item-det-1" live={false} paused={true} baseURL="" />);

  await screen.findByText("Inspect finding");
  await screen.findByText(/"summary": "found 2 issues"/);
  expect(calls).toContain("/api/v1/items/item-det-1");
  expect(calls).toContain("/api/v1/items/item-det-1/detail");
});

test("ItemPage omits Detail section for none and absent without blocking item", async () => {
  for (const status of ["none", "absent"] as const) {
    stubItemFetch("item-det-2", `Item ${status}`, () =>
      new Response(JSON.stringify(envelope<ItemDetailHookData>({ status }))),
    );

    renderWithQuery(<ItemPage id="item-det-2" live={false} paused={true} baseURL="" />);
    await screen.findByText(`Item ${status}`);
    expect(screen.queryByRole("heading", { name: "Detail" })).toBeNull();
    cleanup();
    vi.unstubAllGlobals();
  }
});

test("ItemPage renders inline fault notice when detail hook faults without failing item", async () => {
  const detail: ItemDetailHookData = {
    status: "fault",
    detail: "detail hook exited with status 2",
  };
  stubItemFetch("item-det-3", "Faulting detail item", () =>
    new Response(JSON.stringify(envelope(detail))),
  );

  renderWithQuery(<ItemPage id="item-det-3" live={false} paused={true} baseURL="" />);

  await screen.findByText("Faulting detail item");
  await screen.findByText("Detail hook fault");
  await screen.findByText("detail hook exited with status 2");
});

test("ItemPage renders inline notice when /detail request fails without blocking item", async () => {
  stubItemFetch("item-det-4", "Item with failing detail fetch", () =>
    new Response(
      JSON.stringify({ snapshot: envelope(null).snapshot, error: { code: "store-unreadable", message: "boom" } }),
      { status: 503 },
    ),
  );

  renderWithQuery(<ItemPage id="item-det-4" live={false} paused={true} baseURL="" />);

  await screen.findByText("Item with failing detail fetch");
  await screen.findByText("Detail hook failed");
  await screen.findByText("boom");
});
