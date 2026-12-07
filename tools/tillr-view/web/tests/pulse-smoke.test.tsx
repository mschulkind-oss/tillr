import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { App } from "../src/App";
import type { ControlRoomData, PassRow, SnapshotData } from "../src/models/types";
import { envelope, snapshotData } from "./fixtures";

class SilentSocket {
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  close() {}
}

function makeRealisticSnapshot(now: number): SnapshotData {
  return {
    ...snapshotData,
    alarms: [],
    drain_summary: {
      ...snapshotData.drain_summary,
      active: true,
      running_runs: 2,
      ticks: 42,
      dispatched: 38,
      landed: 34,
      rejected: 2,
      session_grace_ms: 5000,
      last_stop_reason: "queue-drained",
      stop_note: "historical stop before restart",
      stop: {
        reason: "queue-drained",
        at_ms: now - 300_000,
        item_id: "item-prev-1",
        step: "gate",
        sentence: "older stop before current session",
        next: "restart loop",
      },
      session: {
        session_id: "session-pulse-smoke",
        started_at_ms: now - 120_000,
        refreshed_at_ms: now - 1_000,
        next_pass_at_ms: now + 10_000,
        ended_at_ms: null,
        lanes: ["lane-1", "lane-2", "lane-3", "lane-4"],
      },
      profile: {
        profile: "balanced",
        profile_index: 0,
      },
    },
    lanes: [
      { lane_id: "lane-1", state: "leased", work_state: "running", run_id: "run-smoke-1", leased_until_ms: now + 60_000 },
      { lane_id: "lane-2", state: "leased", work_state: "running", run_id: "run-smoke-2", leased_until_ms: now + 60_000 },
      { lane_id: "lane-3", state: "idle", run_id: "", leased_until_ms: null },
      { lane_id: "lane-4", state: "idle", run_id: "", leased_until_ms: null },
    ],
    running_work: {
      ordinary_running: 2,
      express_running: 1,
      command_running: 0,
      agent_limit: 4,
      worktrees: {
        on_disk: 4,
        in_use: 3,
        idle: 1,
        count_limit: 8,
        worktree_bytes: 1024 * 1024 * 64,
        scratch_bytes: 1024 * 1024 * 4,
        total_bytes: 1024 * 1024 * 68,
        disk_budget_bytes: 1024 * 1024 * 1024,
        run_log_bytes: 1024 * 512,
      },
    },
    finished_by_state: {
      landed: 34,
      blocked: 1,
    },
  };
}

function makeRealisticControlRoom(): ControlRoomData {
  return {
    generated_at: "2026-12-07T08:00:00Z",
    empty: false,
    trunk: {
      state: "green",
      failing_checks: [],
    },
    capacity: {
      available: true,
      partial: false,
      lane_cap: 4,
      active_ordinary: 2,
      active_express: 1,
      idle_reasons: {
        dependency_wait: 1,
        no_eligible_work: 1,
      },
    },
    alerts: {
      absent: false,
      active: 2,
      being_fixed: 1,
      fix_queued: 1,
      triaging: 0,
      unhandled: 0,
      rows: [
        {
          alert_id: "ep-smoke-1",
          rule_id: "gate-flake",
          severity: "warning",
          handling_status: "Being fixed",
          summary: "Intermittent check timeout",
          age_ms: 120_000,
          linked_item_id: "item-fix-1",
          linked_item_title: "Fix intermittent check timeout",
          linked_item_state: "in-progress",
        },
        {
          alert_id: "ep-smoke-2",
          rule_id: "lane-stall",
          severity: "warning",
          handling_status: "Fix queued",
          summary: "Slow build step",
          age_ms: 90_000,
          linked_item_id: "item-fix-2",
          linked_item_title: "Speed up build step",
          linked_item_state: "in_queue",
        },
      ],
    },
    oq_runway: {
      before_first_skip: 4,
      current_milestone_ready: 7,
      total_queue_ready: 12,
      held_on_open_rulings: 1,
      current_milestone: "M3",
      highest_impact_blocker: {
        item_id: "item-oq-1",
        item_title: "Clarify gate retry policy",
        question_id: "OQ-17",
        impact_count: 3,
        vantage_url: "https://vantage.example/oq/OQ-17",
      },
      vantage_unavailable: false,
    },
    active_work: {
      active_runs: 3,
      by_milestone: { M3: 2, M4: 1 },
      by_category: { feature: 2, fix: 1 },
    },
    throughput: [
      {
        window: "1h",
        landings_total: 2,
        landings_feature: 1,
        landings_fix: 1,
        landings_doc: 0,
        landings_maintenance: 0,
        items_added: 1,
        queue_start: 13,
        queue_now: 12,
        net_queue_change: -1,
        sample_size: 2,
        partial: false,
      },
      {
        window: "6h",
        landings_total: 8,
        landings_feature: 5,
        landings_fix: 2,
        landings_doc: 1,
        landings_maintenance: 0,
        items_added: 6,
        queue_start: 14,
        queue_now: 12,
        net_queue_change: -2,
        sample_size: 8,
        partial: false,
      },
      {
        window: "24h",
        landings_total: 19,
        landings_feature: 12,
        landings_fix: 5,
        landings_doc: 2,
        landings_maintenance: 0,
        items_added: 14,
        queue_start: 17,
        queue_now: 12,
        net_queue_change: -5,
        sample_size: 19,
        partial: false,
      },
    ],
    queue_trends: {},
    queue_front: {
      limit: 25,
      top_n: 12,
      total_in_queue: 12,
      by_milestone: [
        { milestone: "M3", count: 7, queued: 5, running: 2, blocked: 0 },
        { milestone: "M4", count: 5, queued: 4, running: 1, blocked: 0 },
      ],
    },
    landed_velocity: {
      "2h": {
        window: "2h",
        total_landed: 3,
        partial: false,
        sample_size: 3,
        by_milestone: [{ milestone: "M3", count: 3, features: 2, fixes: 1, docs: 0, maintenance: 0 }],
      },
      "6h": {
        window: "6h",
        total_landed: 8,
        partial: false,
        sample_size: 8,
        by_milestone: [
          { milestone: "M3", count: 6, features: 4, fixes: 1, docs: 1, maintenance: 0 },
          { milestone: "M4", count: 2, features: 1, fixes: 1, docs: 0, maintenance: 0 },
        ],
      },
      "24h": {
        window: "24h",
        total_landed: 19,
        partial: false,
        sample_size: 19,
        by_milestone: [
          { milestone: "M3", count: 14, features: 9, fixes: 3, docs: 2, maintenance: 0 },
          { milestone: "M4", count: 5, features: 3, fixes: 2, docs: 0, maintenance: 0 },
        ],
      },
    },
    efficiency: [
      {
        window: "1h",
        gate_cpu_median_ms: { value: 42_000, sample_size: 2, partial: false },
        over_budget_rate: { value: 0, sample_size: 2, partial: false },
        spend_goodput: { value: 0.91, sample_size: 2, partial: false },
        wheel_spin_rate: { value: 0.04, sample_size: 2, partial: false },
        rebase_rejudge_contention: { count: 1, sample_size: 2, partial: false },
        sample_size: 2,
        partial: false,
      },
      {
        window: "24h",
        gate_cpu_median_ms: { value: 58_500, sample_size: 19, partial: false },
        over_budget_rate: { value: 0.05, sample_size: 19, partial: false },
        spend_goodput: { value: 0.88, sample_size: 19, partial: false },
        wheel_spin_rate: { value: 0.06, sample_size: 19, partial: false },
        rebase_rejudge_contention: { count: 3, sample_size: 19, partial: false },
        sample_size: 19,
        partial: false,
      },
    ],
    hosted_ci: [
      {
        target: "ci/main",
        configured: true,
        published_ref: "refs/heads/main",
        conclusion: "success",
        workflow: "CI",
        in_flight_commits: 0,
      },
    ],
    anomalies: [
      {
        class: "slow_gate",
        severity: "warning",
        headline: "Gate duration trending up on M3",
        target_kind: "item",
        target_id: "item-seed-02",
        deep_link: "/item/item-seed-02",
      },
    ],
  };
}

function makeRealisticPasses(now: number): PassRow[] {
  return [
    {
      dispatched_at_ms: now - 8_000,
      decisions: [
        { item_id: "item-seed-02", place: 1, action: "dispatch", reason: "ready", lane_id: "lane-1", run_id: "run-smoke-1" },
        { item_id: "item-oq-1", place: 2, action: "hold", reason: "owner-blocked" },
      ],
      stop: "moves",
      detail: "dispatched item-seed-02 to lane-1",
    },
  ];
}

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

describe("Observatory Pulse DOM render smoke check", () => {
  test("mounts Pulse at / with realistic control-room and snapshot payloads with zero errors or refusals", async () => {
    const now = Date.now();
    const snapshotPayload = makeRealisticSnapshot(now);
    const controlRoomPayload = makeRealisticControlRoom();
    const passesPayload = makeRealisticPasses(now);

    const uncaughtErrors: unknown[] = [];
    const unhandledRejections: unknown[] = [];
    const onError = (event: ErrorEvent) => uncaughtErrors.push(event.error ?? event.message);
    const onRejection = (event: PromiseRejectionEvent) => unhandledRejections.push(event.reason);
    window.addEventListener("error", onError);
    window.addEventListener("unhandledrejection", onRejection);

    const consoleErrorSpy = vi.spyOn(console, "error").mockImplementation(() => {});

    const requestedPaths: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(String(input), "http://localhost").pathname;
      requestedPaths.push(path);
      switch (path) {
        case "/api/v1/snapshot":
          return new Response(JSON.stringify(envelope(snapshotPayload)), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/control-room":
          return new Response(JSON.stringify(envelope(controlRoomPayload)), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        case "/api/v1/passes":
          return new Response(JSON.stringify(envelope(passesPayload)), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        default:
          throw new Error(`Unexpected API route requested by Pulse: ${path}`);
      }
    });

    vi.stubGlobal("fetch", fetchMock);
    vi.stubGlobal("WebSocket", SilentSocket);
    window.history.replaceState(null, "", "/");

    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    try {
      const { container } = render(
        <QueryClientProvider client={client}>
          <App />
        </QueryClientProvider>,
      );

      // Wait for Pulse main view and all three primary sections to render from the payloads.
      const pulseMain = await screen.findByRole("main", { name: "Pulse" });
      expect(within(pulseMain).getByRole("heading", { level: 1, name: "Pulse" })).toBeTruthy();

      await waitFor(() => {
        expect(within(pulseMain).getByRole("region", { name: "System Health" })).toBeTruthy();
        expect(within(pulseMain).getByRole("region", { name: "Attention" })).toBeTruthy();
        expect(within(pulseMain).getByRole("region", { name: "Outcomes" })).toBeTruthy();
      });

      expect(pulseMain.textContent).toContain("Is the system healthy, and what needs you?");

      // Verify loop summary reflects the live heartbeat rather than the older stop event.
      const loopSummary = screen.getByRole("region", { name: "Loop summary" });
      expect(loopSummary.textContent).toContain("Loop alive: the recorded heartbeat is current.");
      expect(loopSummary.textContent).not.toContain("historical stop before restart");
      expect(loopSummary.textContent).not.toContain("no loop is running");

      // Verify System Health cards.
      const health = within(pulseMain).getByRole("region", { name: "System Health" });
      expect(health.textContent).toContain("Trunk & Push");
      expect(health.textContent).toContain("Main checks green");
      expect(health.textContent).toContain("CI: passing (CI)");
      expect(health.textContent).toContain("Capacity & Bottleneck");
      expect(health.textContent).toContain("2 / 4 active");
      expect(health.textContent).toContain("1 express");
      expect(health.textContent).toContain("Alerts & Backends");
      expect(health.textContent).toContain("2 active: 1 being fixed, 1 fix queued, 0 triaging, 0 unhandled");
      expect(health.textContent).toContain("Seat profile: balanced");

      // Verify Attention cards.
      const attention = within(pulseMain).getByRole("region", { name: "Attention" });
      expect(attention.textContent).toContain("OQ Runway & Owner Blockers");
      expect(attention.textContent).toContain("12");
      expect(attention.textContent).toContain("Clarify gate retry policy");
      expect(attention.textContent).toContain("Active Work & Anomalies");
      expect(attention.textContent).toContain("3 active");
      expect(attention.textContent).toContain("Gate duration trending up on M3");

      // Verify Outcomes cards and velocity window interaction.
      const outcomes = within(pulseMain).getByRole("region", { name: "Outcomes" });
      expect(outcomes.textContent).toContain("Throughput & Queue");
      expect(within(outcomes).getByRole("grid", { name: "Throughput and queue by window" })).toBeTruthy();
      expect(outcomes.textContent).toContain("Speed & Efficiency");
      expect(outcomes.textContent).toContain("Gate CPU med");
      expect(outcomes.textContent).toContain("Goodput");
      expect(outcomes.textContent).toContain("Queue Front & Velocity");
      expect(outcomes.textContent).toContain("Top-25 front");
      expect(outcomes.textContent).toContain("19 landed (24h)");

      fireEvent.click(within(outcomes).getByRole("button", { name: "2h" }));
      expect(outcomes.textContent).toContain("3 landed (2h)");

      // Zero unknown-route errors and zero refusal or error states.
      expect(container.querySelectorAll("[data-refusal]")).toHaveLength(0);
      expect(container.querySelectorAll('[role="alert"]')).toHaveLength(0);
      expect(container.textContent).not.toContain("unknown-route");
      expect(container.textContent).not.toContain("This page is not built yet");
      expect(container.textContent).not.toContain("Page unavailable");
      expect(container.textContent).not.toContain("the face refused");
      expect(container.textContent).not.toContain("Snapshot refused");
      expect(container.textContent).not.toContain("Passes refused");
      expect(container.textContent).not.toContain("Reading control room…");

      expect(requestedPaths).toContain("/api/v1/snapshot");
      expect(requestedPaths).toContain("/api/v1/control-room");
      expect(requestedPaths).toContain("/api/v1/passes");

      // Zero uncaught errors and zero console.error calls.
      expect(uncaughtErrors).toEqual([]);
      expect(unhandledRejections).toEqual([]);
      expect(consoleErrorSpy).not.toHaveBeenCalled();
    } finally {
      window.removeEventListener("error", onError);
      window.removeEventListener("unhandledrejection", onRejection);
    }
  });
});
