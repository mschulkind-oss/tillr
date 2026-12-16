import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import { App } from "../src/App";
import { ObservatoryHeaderBar } from "../src/components/ObservatoryHeaderBar";
import type { SnapshotData } from "../src/models/types";
import { envelope, liveSnapshotData, snapshotData } from "./fixtures";

class SilentSocket { close() {} }
afterEach(() => { cleanup(); vi.unstubAllGlobals(); window.history.replaceState(null, "", "/"); });

function mountAppWithSnapshot(data: SnapshotData) {
  window.history.replaceState(null, "", "/");
  vi.stubGlobal("WebSocket", SilentSocket);
  const fetch = vi.fn(async (input: RequestInfo | URL) => {
    switch (new URL(String(input), "http://localhost").pathname) {
      case "/api/v1/lanes": return new Response(JSON.stringify(envelope([])));
      case "/api/v1/alerts": return new Response(JSON.stringify(envelope({ absent: false, counts: { total: 0, active: 0, open: 0, acknowledged: 0, silenced: 0, resolved: 0, unsettled: 0, uninvestigated: 0, investigating: 0, investigated: 0, settled: 0, active_silences: 0 }, episodes: [], active_silences: [] })));
      case "/api/v1/snapshot": return new Response(JSON.stringify(envelope(data)));
      case "/api/v1/passes": return new Response(JSON.stringify(envelope([])));
      case "/api/v1/running-work": return new Response(JSON.stringify(envelope({ summary: { active_runs: 0, active_items: 0, busy_lanes: 0, idle_lanes: 0, lanes: [], worktrees: { on_disk: 0, count_limit: 0, bytes_on_disk: 0 } }, rows: [] })));
      case "/api/v1/why": return new Response(JSON.stringify(envelope({ rows: [], summary: { lanes_busy: 0, lanes_offered: 0, running: 0, could_run: 0, held: {} } })));
      default: throw new Error(`Unexpected route: ${input}`);
    }
  });
  vi.stubGlobal("fetch", fetch);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(<QueryClientProvider client={client}><App /></QueryClientProvider>);
}

test("non-landing store hides Trunk nav and shows finished_by_state in LoopSummary", async () => {
  const nonLanding: SnapshotData = {
    ...snapshotData,
    completes: "hook",
    finished_by_state: { landed: 0, confirmed: 2, rejected: 1 },
  };
  const { container } = mountAppWithSnapshot(nonLanding);
  await screen.findByText(/finished: confirmed 2 · landed 0 · rejected 1/);
  const nav = screen.getByRole("navigation", { name: "Observatory" });
  expect(nav.querySelectorAll("a")).toHaveLength(3);
  expect(screen.queryByRole("link", { name: "Trunk" })).toBeNull();
  expect(screen.getByRole("link", { name: "Pulse" })).toBeTruthy();
  expect(screen.getByRole("link", { name: "Queue" })).toBeTruthy();
  expect(screen.getByRole("link", { name: "Trace & Cost" })).toBeTruthy();
  expect(container.querySelector(".loop-summary__finished")?.textContent).toContain("confirmed 2 · landed 0 · rejected 1");
});

test("git-landing store keeps Trunk nav visible", async () => {
  const landing: SnapshotData = {
    ...snapshotData,
    completes: "landing",
    finished_by_state: { landed: 2 },
  };
  mountAppWithSnapshot(landing);
  await screen.findByRole("link", { name: "Trunk" });
  const nav = screen.getByRole("navigation", { name: "Observatory" });
  expect(nav.querySelectorAll("a")).toHaveLength(4);
});

test("ObservatoryHeaderBar hides PushPill, GateLine, and landed count when completes !== landing", () => {
  const noFilter = {
    filter: { text: "", states: [], view: "queue" as const },
    shown: 1,
    onToggleState: () => {},
    onClearFilter: () => {},
  };
  const nonLandingData: SnapshotData = {
    ...liveSnapshotData,
    completes: "hook",
    finished_by_state: { landed: 0, confirmed: 3, rejected: 1 },
    push: {
      what: "unpublished",
      unpublished_green_count: 1,
      unpublished_main_count: 2,
      state_kind: "push-ok",
      remote: "origin",
      ref: "main",
    },
  };
  const { container, rerender } = render(
    <ObservatoryHeaderBar snapshot={envelope(nonLandingData)} error={null} onRefresh={() => {}} refreshing={false} live={true} {...noFilter} />,
  );
  expect(container.querySelector(".push-pill")).toBeNull();
  expect(container.querySelector(".head-gate-row")).toBeNull();
  expect(container.textContent).not.toContain(`${nonLandingData.drain_summary.landed} landed`);
  expect(container.querySelector(".head-finished-row")?.textContent).toContain("finished: confirmed 3 · landed 0 · rejected 1");

  const landingData: SnapshotData = {
    ...nonLandingData,
    completes: "landing",
    finished_by_state: { landed: 2 },
  };
  rerender(
    <ObservatoryHeaderBar snapshot={envelope(landingData)} error={null} onRefresh={() => {}} refreshing={false} live={true} {...noFilter} />,
  );
  expect(container.querySelector(".push-pill")).not.toBeNull();
  expect(container.querySelector(".head-gate-row")).not.toBeNull();
  expect(container.textContent).toContain(`${landingData.drain_summary.landed} landed`);
});
