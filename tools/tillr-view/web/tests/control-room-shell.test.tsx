import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { App } from "../src/App";
import { EpistemicBadge } from "../src/components/EpistemicBadge";
import { ObservatoryShell } from "../src/components/ObservatoryShell";
import { PartialIndicator } from "../src/components/PartialIndicator";
import { adminRoute } from "../src/models/admin";
import { useControlRoomQuery } from "../src/models/queries";
import { useObservatorySocket } from "../src/models/socket";
import type { ControlRoomData } from "../src/models/types";
import { envelope, snapshotData } from "./fixtures";

class SilentSocket {
  close() {}
}

class MockSocket {
  static opened: MockSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  constructor(public readonly url: string) {
    MockSocket.opened.push(this);
  }
  accept() {
    this.onopen?.();
  }
  deliver(frame: unknown) {
    this.onmessage?.({ data: JSON.stringify(frame) });
  }
  close() {
    this.onclose?.();
  }
}

afterEach(() => {
  cleanup();
  MockSocket.opened = [];
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

const emptyControlRoom: ControlRoomData = {
  generated_at: "2026-12-06T12:00:00Z",
  empty: true,
  trunk: { state: "green", failing_checks: [] },
  capacity: {
    available: true,
    partial: false,
    lane_cap: 2,
    active_ordinary: 0,
    active_express: 0,
    idle_reasons: { no_eligible_work: 2 },
  },
  alerts: {
    absent: false,
    active: 0,
    being_fixed: 0,
    fix_queued: 0,
    triaging: 0,
    unhandled: 0,
    rows: [],
  },
  oq_runway: {
    before_first_skip: 0,
    current_milestone_ready: 0,
    total_queue_ready: 0,
    held_on_open_rulings: 0,
    vantage_unavailable: false,
  },
  active_work: { active_runs: 0, by_milestone: {}, by_category: {} },
  throughput: [],
  queue_trends: {},
  efficiency: [],
  hosted_ci: [],
  anomalies: [],
};

function stubAppFetch() {
  return vi.fn(async (input: RequestInfo | URL) => {
    const path = new URL(String(input), "http://localhost").pathname;
    switch (path) {
      case "/api/v1/snapshot":
        return new Response(JSON.stringify(envelope(snapshotData)));
      case "/api/v1/passes":
        return new Response(JSON.stringify(envelope([])));
      case "/api/v1/why":
        return new Response(JSON.stringify(envelope({ rows: [], summary: {} })));
      case "/api/v1/lanes":
        return new Response(JSON.stringify(envelope([])));
      case "/api/v1/running-work":
        return new Response(
          JSON.stringify(
            envelope({
              summary: {
                active_runs: 0,
                active_items: 0,
                busy_lanes: 0,
                idle_lanes: 0,
                lanes: [],
                worktrees: { on_disk: 0, count_limit: 0, bytes_on_disk: 0 },
              },
              rows: [],
            }),
          ),
        );
      case "/api/v1/alerts":
        return new Response(
          JSON.stringify(
            envelope({
              absent: false,
              counts: {
                total: 0,
                active: 0,
                open: 0,
                acknowledged: 0,
                silenced: 0,
                resolved: 0,
                unsettled: 0,
                uninvestigated: 0,
                investigating: 0,
                investigated: 0,
                settled: 0,
                active_silences: 0,
              },
              episodes: [],
              active_silences: [],
            }),
          ),
        );
      case "/api/v1/designs":
        return new Response(
          JSON.stringify(
            envelope({
              designs: [],
              arrivals: {
                within_lifetime: 0,
                after_lifetime: 0,
                no_session: 0,
                unmeasured: 0,
              },
            }),
          ),
        );
      case "/api/v1/admin/tables":
        return new Response(JSON.stringify(envelope({ tables: [] })));
      case "/api/v1/perf/checks":
        return new Response(JSON.stringify(envelope({ checks: [] })));
      case "/api/v1/perf/items":
        return new Response(JSON.stringify(envelope({ items: [] })));
      case "/api/v1/perf/cpu":
        return new Response(
          JSON.stringify(
            envelope({
              samples: [],
              summary: { count: 0, median_ms: null, p95_ms: null, max_ms: null },
            }),
          ),
        );
      case "/api/v1/checks/gate-unit":
        return new Response(
          JSON.stringify(envelope({ check_id: "gate-unit", executions: [] })),
        );
      case "/api/v1/runs/run-1":
        return new Response(
          JSON.stringify(
            envelope({
              run: {
                run_id: "run-1",
                item_id: "item-1",
                seat: "build",
                backend: "pi",
                status: "completed",
                started_at_ms: 1000,
                finished_at_ms: 2000,
              },
              stages: [],
              claims: [],
              cost: { turns: null, tokens: null, cost_total_usd: null, note: "" },
              completeness: {
                log_state: "absent",
                proc_state: "absent",
                git_state: "absent",
                brief_state: "absent",
                note: "",
              },
              artifacts: [],
            }),
          ),
        );
      case "/api/v1/runs/run-1/timeline":
        return new Response(
          JSON.stringify(envelope({ spans: [], critical_path: [], total_ms: 0 })),
        );
      case "/api/v1/runs/run-1/exchanges":
        return new Response(JSON.stringify(envelope({ exchanges: [] })));
      case "/api/v1/runs/run-1/gate":
        return new Response(JSON.stringify(envelope({ spans: [], skipped: [] })));
      case "/api/v1/runs/run-1/transcript":
        return new Response(
          JSON.stringify(
            envelope({ entries: [], has_more: false, before: null, cursor: "" }),
          ),
        );
      default:
        throw new Error(`Unexpected route: ${path}`);
    }
  });
}

describe("Control Room shell & navigation (ocr5)", () => {
  test("ObservatoryShell renders three primary links and Internals menu with all Tier 2 links", () => {
    render(
      <ObservatoryShell
        route="/"
        snapshot={envelope(snapshotData)}
        snapshotError={null}
        live
        paused={false}
        onPause={() => {}}
        onRefresh={() => {}}
      >
        <main>body</main>
      </ObservatoryShell>,
    );

    const nav = screen.getByRole("navigation", { name: "Observatory" });
    const links = [...nav.querySelectorAll("a")];
    expect(links.map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
      ["Pulse", "/"],
      ["Queue", "/queue"],
      ["Trunk", "/trunk"],
      ["Trace & Cost", "/trace"],
      ["Benchmarks", "/benchmarks"],
    ]);
    expect(links[0].getAttribute("aria-current")).toBe("page");

    const toggle = screen.getByRole("button", { name: "Internals ▾" });
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");

    const menuItems = [...screen.getByRole("menu", { name: "Internals" }).querySelectorAll("a")];
    expect(menuItems.map((a) => [a.textContent, a.getAttribute("href")])).toEqual([
      ["Performance", "/performance"],
      ["Runs", "/runs"],
      ["Passes", "/internals/passes"],
      ["Graph", "/internals/graph"],
      ["Alerts", "/internals/alerts"],
      ["Designs", "/internals/designs"],
      ["Admin", "/internals/admin"],
    ]);

    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("menu", { name: "Internals" })).toBeNull();
    expect(screen.getByRole("button", { name: "Pause updates" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Refresh" })).toBeTruthy();
  });

  test("ObservatoryShell on /trace renders one compact bar with alarms behind a toggle", () => {
    const { container } = render(
      <ObservatoryShell
        route="/trace"
        snapshot={envelope(snapshotData)}
        snapshotError={null}
        live
        paused={false}
        onPause={() => {}}
        onRefresh={() => {}}
      >
        <main>body</main>
      </ObservatoryShell>,
    );

    expect(container.querySelector(".observatory-nav--compact")).not.toBeNull();
    expect(container.querySelector(".observatory-nav__freshness")).toBeNull();
    expect(container.querySelector(".loop-band")).toBeNull();
    expect(screen.getByRole("navigation", { name: "Observatory" }).querySelectorAll("a")[3].getAttribute("aria-current")).toBe("page");
    expect(screen.getByRole("button", { name: "Pause" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Refresh" })).toBeTruthy();
    expect(container.querySelector(".observatory-status-pill")?.textContent).toMatch(/^(STOPPED|RUNNING)/);
  });

  test("redirects /items -> /queue and /questions -> /queue?tab=owner-blocked in place", async () => {
    vi.stubGlobal("WebSocket", SilentSocket);
    vi.stubGlobal("fetch", stubAppFetch());
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });

    window.history.replaceState(null, "", "/items");
    render(
      <QueryClientProvider client={client}>
        <App />
      </QueryClientProvider>,
    );
    await screen.findByRole("heading", { name: "Queue & Priorities", level: 1 });
    await waitFor(() =>
      expect(window.location.pathname + window.location.search).toBe("/queue"),
    );

    cleanup();
    window.history.replaceState(null, "", "/questions");
    render(
      <QueryClientProvider client={client}>
        <App />
      </QueryClientProvider>,
    );
    await screen.findByRole("heading", { name: "Queue & Priorities", level: 1 });
    await waitFor(() =>
      expect(window.location.pathname + window.location.search).toBe(
        "/queue?tab=owner-blocked",
      ),
    );
  });

  test.each([
    ["/queue", "Queue & Priorities"],
    ["/internals/passes", "Passes"],
    ["/passes", "Passes"],
    ["/internals/graph", "Dependency graph"],
    ["/graph", "Dependency graph"],
    ["/internals/alerts", "Watch alerts"],
    ["/alerts", "Alerts & Handling"],
    ["/internals/designs", "Designs"],
    ["/designs", "Designs"],
    ["/internals/admin", "Admin"],
    ["/admin", "Admin"],
    ["/runs", "Runs"],
    ["/performance", "Performance"],
    ["/check/gate-unit", "Check gate-unit"],
    ["/lane/lane-1", "Lane lane-1"],
  ])("route %s renders %s", async (route, heading) => {
    vi.stubGlobal("WebSocket", SilentSocket);
    vi.stubGlobal("fetch", stubAppFetch());
    window.history.replaceState(null, "", route);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <App />
      </QueryClientProvider>,
    );
    await screen.findByRole("heading", { name: new RegExp(heading), level: 1 });
  });

  test("adminRoute parses both /admin and /internals/admin routes", () => {
    expect(adminRoute("/internals/admin")).toEqual({ view: "index" });
    expect(adminRoute("/internals/admin/events?sort=kind")).toEqual({
      view: "table",
      table: "events",
      params: new URLSearchParams("sort=kind"),
    });
    expect(adminRoute("/internals/admin/events/42")).toEqual({
      view: "row",
      table: "events",
      rowid: "42",
    });
  });

  test("PartialIndicator collapses Tier 1 provenance noise while EpistemicBadge keeps 7 states in Tier 2", () => {
    const { container, rerender } = render(
      <>
        <PartialIndicator state="observed" />
        <PartialIndicator state="derived_clock" />
        <PartialIndicator partial reason="Incomplete 24h window" />
      </>,
    );
    const indicators = container.querySelectorAll(".partial-indicator");
    expect(indicators).toHaveLength(2);
    expect(indicators[0].textContent).toBe("~");
    expect(indicators[0].getAttribute("title")).toContain("Estimated clock");
    expect(indicators[1].getAttribute("title")).toBe("Incomplete 24h window");

    rerender(
      <div>
        {[
          "observed",
          "derived_clock",
          "unobserved_seam",
          "unreadable",
          "absent",
          "lane_copy",
          "no_clock",
        ].map((state) => (
          <EpistemicBadge key={state} state={state} />
        ))}
      </div>,
    );
    expect(container.querySelectorAll(".epistemic-badge")).toHaveLength(7);
  });

  test("useControlRoomQuery integrates with WebSocket invalidation and honest Pause freezing", async () => {
    vi.stubGlobal("WebSocket", MockSocket);
    let seq = 1;
    const fetch = vi.fn(async () => {
      seq += 1;
      return new Response(
        JSON.stringify(
          envelope({
            ...emptyControlRoom,
            oq_runway: { ...emptyControlRoom.oq_runway, total_queue_ready: seq },
          }),
        ),
      );
    });
    vi.stubGlobal("fetch", fetch);

    function Probe({ paused }: { paused: boolean }) {
      const { live } = useObservatorySocket({ url: "ws://localhost/api/v1/ws", paused });
      const q = useControlRoomQuery(live, paused);
      return <div data-testid="ready">{q.data?.data.oq_runway.total_queue_ready ?? "loading"}</div>;
    }

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={client}>
        <Probe paused={false} />
      </QueryClientProvider>,
    );
    await waitFor(() => expect(screen.getByTestId("ready").textContent).toBe("2"));

    const socket = MockSocket.opened[0];
    act(() => socket.accept());
    await waitFor(() => expect(screen.getByTestId("ready").textContent).toBe("3"));

    act(() =>
      socket.deliver({
        type: "snapshot.invalidated",
        event_head_seq: 10,
        changed: ["control-room"],
      }),
    );
    await waitFor(() => expect(screen.getByTestId("ready").textContent).toBe("4"));

    // Pause freezes WebSocket invalidations.
    rerender(
      <QueryClientProvider client={client}>
        <Probe paused={true} />
      </QueryClientProvider>,
    );
    act(() =>
      socket.deliver({
        type: "snapshot.invalidated",
        event_head_seq: 11,
        changed: ["control-room"],
      }),
    );
    await act(async () => {
      await new Promise((r) => setTimeout(r, 30));
    });
    expect(screen.getByTestId("ready").textContent).toBe("4");
  });
});
