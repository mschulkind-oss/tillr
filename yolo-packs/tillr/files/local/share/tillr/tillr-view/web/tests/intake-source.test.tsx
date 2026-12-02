import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { ItemDetailPane } from "../src/components/ItemDetailPane";
import { ItemPage } from "../src/components/ItemRunPages";
import type { ItemData } from "../src/models/types";

function makeItemData(intakeSource?: string): ItemData {
  return {
    item: {
      item_id: "item-door-1",
      title: "Surface intake_source",
      body_ref: "",
      design_doc: "",
      intake_source: intakeSource,
      allowed_paths: [],
      projected_state: {
        state: "in-queue",
        raw_state: "in-queue",
        waiting_on: [],
      },
    },
    criteria: [],
    blocked_by: [],
    closed_blockers: [],
    decisions: [],
    attempts: [],
    verdicts: [],
    runs: [],
    owner_decisions: [],
    state_moves: [],
  };
}

describe("Item intake_source door rendering", () => {
  const originalFetch = globalThis.fetch;

  beforeEach(() => {
    vi.restoreAllMocks();
  });

  afterEach(() => {
    cleanup();
    globalThis.fetch = originalFetch;
  });

  test.each([
    ["sync-design", "Roadmap design sync"],
    ["sync-plan", "Companion-plan task sync"],
    ["sync-block", "Item-comment sync"],
    ["idea", "Saved idea"],
    ["comment", "Owner review comment"],
    ["request", "Request"],
    ["doc-triage", "Document triage"],
    ["split", "Split part"],
    ["generated", "Loop repair"],
    ["apply", "Structured record"],
    [undefined, "not recorded"],
  ])("ItemDetailPane renders %s as %s", (source, label) => {
    const data = makeItemData(source);
    render(
      <ItemDetailPane
        itemId={data.item.item_id}
        item={data}
        itemError={null}
        loading={false}
        onRetry={() => {}}
        latestRun={null}
        updatedAtMs={null}
        selectedRunId={null}
        onSelectRun={() => {}}
        doc={{ doc: undefined, error: null, pending: false, onRetry: () => {}, baseUrl: "" }}
      />
    );
    expect(screen.getByText("Door")).toBeTruthy();
    expect(screen.getByText(label)).toBeTruthy();
  });

  test("ItemPage renders door in words from API response", async () => {
    const data = makeItemData("request");
    globalThis.fetch = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url.endsWith("/doc")) {
        return new Response(
          JSON.stringify({
            snapshot: {
              store_path: ".tillr/state.db",
              schema_version: 1,
              event_head_seq: 1,
              generated_at: "2026-12-02T00:00:00Z",
            },
            error: { code: "no-design-doc", message: "no design doc" },
          }),
          { status: 404, headers: { "content-type": "application/json" } }
        );
      }
      if (url.includes("/api/v1/items/")) {
        return new Response(
          JSON.stringify({
            snapshot: {
              store_path: ".tillr/state.db",
              schema_version: 1,
              event_head_seq: 1,
              generated_at: "2026-12-02T00:00:00Z",
            },
            data,
          }),
          { status: 200, headers: { "content-type": "application/json" } }
        );
      }
      return new Response(
        JSON.stringify({
          snapshot: {
            store_path: ".tillr/state.db",
            schema_version: 1,
            event_head_seq: 1,
            generated_at: "2026-12-02T00:00:00Z",
          },
          data: { items: [], lanes: [], runs: [] },
        }),
        { status: 200, headers: { "content-type": "application/json" } }
      );
    }) as unknown as typeof fetch;

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    render(
      <QueryClientProvider client={client}>
        <ItemPage id="item-door-1" live={false} paused baseURL="" />
      </QueryClientProvider>
    );

    expect(await screen.findByText("Door")).toBeTruthy();
    expect(await screen.findByText("Request")).toBeTruthy();
  });
});
