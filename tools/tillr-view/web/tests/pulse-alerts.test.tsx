import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, test, vi } from "vitest";
import { App } from "../src/App";
import { AlertsHandlingPage } from "../src/components/AlertsPage";
import { Home } from "../src/components/Home";
import type { ControlRoomData } from "../src/models/types";
import { envelope, snapshotData } from "./fixtures";

class SilentSocket {
  close() {}
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

const BANNED_JARGON =
  /\b(pass|dispatch|settling|epistemic_state|unobserved_seam|lane_copy|operator_next)\b/i;

function makePopulatedControlRoom(overrides: Partial<ControlRoomData> = {}): ControlRoomData {
  return {
    generated_at: "2026-12-06T12:00:00Z",
    empty: false,
    trunk: { state: "green", failing_checks: [] },
    capacity: {
      available: true,
      partial: false,
      lane_cap: 15,
      active_ordinary: 4,
      active_express: 1,
      idle_reasons: {
        trunk_repair_lock: 6,
        path_fence: 3,
        owner_wait: 2,
        dependency_wait: 0,
        backend_alarm: 0,
        no_eligible_work: 0,
        other: 0,
      },
    },
    alerts: {
      absent: false,
      active: 4,
      being_fixed: 1,
      fix_queued: 1,
      triaging: 1,
      unhandled: 1,
      rows: [
        {
          alert_id: "alert-1",
          rule_id: "gate-stall-rule",
          severity: "high",
          handling_status: "Being fixed",
          summary: "Main test suite has stalled for 20 minutes",
          age_ms: 20 * 60_000,
          linked_item_id: "item-fix-stall",
          linked_item_title: "Unstick main test suite runner",
          linked_item_state: "working",
        },
        {
          alert_id: "alert-2",
          rule_id: "disk-high-rule",
          severity: "warning",
          handling_status: "Fix queued",
          summary: "Worktree disk usage is above 80%",
          age_ms: 45 * 60_000,
          linked_item_id: "item-fix-disk",
          linked_item_title: "Prune stale worktrees",
          linked_item_state: "in_queue",
        },
        {
          alert_id: "alert-3",
          rule_id: "backend-quota-rule",
          severity: "warning",
          handling_status: "Triaging",
          summary: "Secondary model backend returned rate-limit errors",
          age_ms: 10 * 60_000,
        },
        {
          alert_id: "alert-4",
          rule_id: "unhandled-slow-rule",
          severity: "high",
          handling_status: "Unhandled",
          summary: "Gate queue latency exceeded 15 minutes",
          age_ms: 135 * 60_000,
        },
      ],
    },
    oq_runway: {
      before_first_skip: 3,
      current_milestone_ready: 5,
      total_queue_ready: 9,
      held_on_open_rulings: 2,
      current_milestone: "M2",
      highest_impact_blocker: {
        item_id: "item-blocked-oq",
        item_title: "Add export filter for audit logs",
        design_doc: "docs/design/audit-export.md",
        question_id: "OQ-42",
        question: "Should CSV include archived rows?",
        impact_count: 2,
        vantage_url: "https://vantage.example/#/docs/design/audit-export.md#OQ-42",
      },
      vantage_unavailable: false,
    },
    active_work: {
      active_runs: 4,
      by_milestone: { Fixer: 1, M2: 2, Request: 1 },
      by_category: { fix: 1, feature: 2, doc: 1 },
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
        queue_start: 10,
        queue_now: 9,
        net_queue_change: -1,
        sample_size: 2,
        partial: false,
      },
      {
        window: "24h",
        landings_total: 12,
        landings_feature: 6,
        landings_fix: 4,
        landings_doc: 2,
        landings_maintenance: 0,
        items_added: 10,
        queue_start: 11,
        queue_now: 9,
        net_queue_change: -2,
        sample_size: 12,
        partial: false,
      },
      {
        window: "48h",
        landings_total: 20,
        landings_feature: 10,
        landings_fix: 6,
        landings_doc: 4,
        landings_maintenance: 0,
        items_added: 18,
        queue_start: 11,
        queue_now: 9,
        net_queue_change: -2,
        sample_size: 20,
        partial: true,
      },
      {
        window: "7d",
        landings_total: 45,
        landings_feature: 25,
        landings_fix: 12,
        landings_doc: 8,
        landings_maintenance: 0,
        items_added: 40,
        queue_start: 14,
        queue_now: 9,
        net_queue_change: -5,
        sample_size: 45,
        partial: true,
      },
    ],
    queue_trends: {},
    efficiency: [
      {
        window: "24h",
        gate_cpu_median_ms: { value: 4200, sample_size: 12, partial: false },
        over_budget_rate: { value: 0.05, sample_size: 12, partial: false },
        spend_goodput: { value: 0.85, sample_size: 12, partial: false },
        wheel_spin_rate: { value: 0.08, sample_size: 12, partial: false },
        rebase_rejudge_contention: { count: 2, sample_size: 12, partial: false },
        sample_size: 12,
        partial: false,
      },
      {
        window: "7d",
        gate_cpu_median_ms: { value: 5100, sample_size: 45, partial: true },
        over_budget_rate: { value: 0.1, sample_size: 45, partial: true },
        spend_goodput: { value: 0.8, sample_size: 45, partial: true },
        wheel_spin_rate: { value: null, sample_size: 0, partial: true },
        rebase_rejudge_contention: { count: 5, sample_size: 45, partial: true },
        sample_size: 45,
        partial: true,
      },
    ],
    hosted_ci: [
      {
        target: "origin/main",
        workflow: "ci-main",
        configured: true,
        conclusion: "success",
        in_flight_commits: 0,
      },
    ],
    anomalies: [
      {
        class: "long-running-fixer",
        severity: "high",
        headline: "Fixer running 42m on main suite",
        item_id: "item-fix-stall",
        item_title: "Unstick main test suite runner",
        run_id: "run-fixer-1",
        target_kind: "run",
        target_id: "run-fixer-1",
        deep_link: "/run/run-fixer-1",
      },
    ],
    ...overrides,
  };
}

describe("Pulse (/)", () => {
  test("renders single-viewport three-row executive cards with zero full tables, zero sparklines, and zero banned jargon", () => {
    const data = makePopulatedControlRoom();
    const { container } = render(
      <Home controlRoom={data} snapshot={snapshotData} vantageBaseUrl="https://vantage.example" />,
    );

    expect(container.querySelectorAll("table")).toHaveLength(0);
    expect(container.querySelectorAll("canvas")).toHaveLength(0);

    const health = screen.getByRole("region", { name: "System Health" });
    const attention = screen.getByRole("region", { name: "Attention" });
    const outcomes = screen.getByRole("region", { name: "Outcomes" });

    // System Health Row
    const trunkCard = within(health).getByRole("link", { name: /Trunk & Push/ });
    expect(trunkCard.getAttribute("href")).toBe("/trunk");
    expect(trunkCard.textContent).toContain("Green");
    expect(trunkCard.textContent).toContain("CI: passing (ci-main)");

    const capCard = within(health).getByRole("link", { name: /Capacity & Bottleneck/ });
    expect(capCard.getAttribute("href")).toBe("/queue");
    expect(capCard.textContent).toContain("4 / 15 active");
    expect(capCard.textContent).toContain("1 express");
    expect(capCard.textContent).toContain("6 trunk repair · 3 overlapping paths · 2 owner wait");

    const alertsCard = within(health).getByRole("link", { name: /Alerts & Backends/ });
    expect(alertsCard.getAttribute("href")).toBe("/alerts");
    expect(alertsCard.className).toContain("pulse-card--alarm");
    expect(alertsCard.textContent).toContain("4 active: 1 being fixed, 1 fix queued, 1 triaging, 1 unhandled");

    // Attention Row
    expect(within(attention).getByRole("link", { name: /OQ Runway & Owner Blockers/ }).getAttribute("href")).toBe(
      "/queue?tab=owner-blocked",
    );
    expect(within(attention).getByRole("link", { name: "Open Vantage ↗" }).getAttribute("href")).toBe(
      "https://vantage.example/#/docs/design/audit-export.md#OQ-42",
    );
    expect(within(attention).getByRole("link", { name: "Add export filter for audit logs" }).getAttribute("href")).toBe(
      "/item/item-blocked-oq",
    );
    expect(attention.textContent).toContain("Before first skip");
    expect(attention.textContent).toContain("Current milestone (M2)");
    expect(attention.textContent).toContain("Total queue ready");

    expect(within(attention).getByRole("link", { name: /Active Work & Anomalies/ }).getAttribute("href")).toBe("/queue");
    expect(within(attention).getByRole("link", { name: /Fixer running 42m on main suite/ }).getAttribute("href")).toBe(
      "/run/run-fixer-1",
    );

    // Outcomes Row
    const throughputCard = within(outcomes).getByRole("link", { name: /Throughput & Queue/ });
    expect(throughputCard.getAttribute("href")).toBe("/trunk");
    for (const win of ["1h", "24h", "48h", "7d"]) {
      expect(throughputCard.textContent).toContain(win);
    }
    expect(throughputCard.textContent).toContain("11 → 9 (-2)");

    const effCard = within(outcomes).getByRole("link", { name: /Speed & Efficiency/ });
    expect(effCard.getAttribute("href")).toBe("/performance");
    expect(effCard.textContent).toContain("4.2s");
    expect(effCard.textContent).toContain("85.0%");
    expect(effCard.textContent).toContain("—");

    // Three-way encoding: every status badge has an SVG glyph
    const badges = container.querySelectorAll(".pulse-status");
    expect(badges.length).toBeGreaterThanOrEqual(4);
    for (const badge of badges) {
      expect(badge.querySelector("svg.state-glyph")).not.toBeNull();
    }

    // Zero banned tillr jargon in Tier 1 copy
    expect(container.textContent).not.toMatch(BANNED_JARGON);
    expect(container.textContent).not.toContain("NaN");
  });

  test("hides CI chip when hosted_ci is unconfigured and turns trunk red when failing", () => {
    const data = makePopulatedControlRoom({
      hosted_ci: [],
      trunk: { state: "red", red_sha: "abc1234def", failing_checks: ["go-test-drain"] },
      alerts: { absent: false, active: 0, being_fixed: 0, fix_queued: 0, triaging: 0, unhandled: 0, rows: [] },
    });
    const { container } = render(<Home controlRoom={data} />);
    expect(container.textContent).not.toContain("CI:");
    const health = screen.getByRole("region", { name: "System Health" });
    const trunkCard = within(health).getByRole("link", { name: /Trunk & Push/ });
    expect(trunkCard.className).toContain("pulse-card--alarm");
    expect(trunkCard.textContent).toContain("Red");
    expect(trunkCard.textContent).toContain("Failing: go-test-drain");
    const alertsCard = within(health).getByRole("link", { name: /Alerts & Backends/ });
    expect(alertsCard.className).not.toContain("pulse-card--alarm");
  });

  test("empty/fresh store renders explicit healthy empty copy with zero NaN", () => {
    const emptyData: ControlRoomData = {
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
      alerts: { absent: false, active: 0, being_fixed: 0, fix_queued: 0, triaging: 0, unhandled: 0, rows: [] },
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
    const { container } = render(<Home controlRoom={emptyData} />);
    expect(container.textContent).toContain("Queue is empty; 0 active lanes; no landings in the last 24h.");
    expect(container.textContent).toContain("No throughput history yet.");
    expect(container.textContent).toContain("No efficiency metrics yet.");
    expect(container.textContent).not.toContain("NaN");
    expect(container.textContent).not.toMatch(BANNED_JARGON);
  });

  test("missing Vantage index renders explicit warning banner instead of claiming Nothing waiting on you", () => {
    const data = makePopulatedControlRoom({
      oq_runway: {
        before_first_skip: 0,
        current_milestone_ready: 0,
        total_queue_ready: 0,
        held_on_open_rulings: 0,
        highest_impact_blocker: null,
        vantage_unavailable: true,
      },
    });
    const { container } = render(<Home controlRoom={data} />);
    const warning = screen.getByRole("alert");
    expect(warning.textContent).toContain("Design question counts unavailable — Vantage index could not be read.");
    expect(container.textContent).not.toContain("Nothing waiting on you");
  });

  test("transitions cleanly from loading (undefined) to loaded controlRoom without hook-order errors", () => {
    const data = makePopulatedControlRoom({
      queue_front: {
        limit: 25,
        top_n: 5,
        total_in_queue: 5,
        by_milestone: [{ milestone: "M1", count: 5, queued: 5, running: 0, blocked: 0 }],
      },
      landed_velocity: {
        "2h": { window: "2h", total_landed: 1, partial: false, sample_size: 1, by_milestone: [] },
        "6h": { window: "6h", total_landed: 2, partial: false, sample_size: 2, by_milestone: [] },
        "24h": { window: "24h", total_landed: 3, partial: false, sample_size: 3, by_milestone: [] },
      },
    });
    const { rerender, container } = render(<Home controlRoom={undefined} />);
    expect(screen.getByRole("status").textContent).toContain("Reading control room");
    rerender(<Home controlRoom={data} />);
    expect(container.textContent).toContain("Queue Front & Velocity");
    expect(container.textContent).toContain("Top-25 front");
  });
});

describe("Alerts & Handling (/alerts)", () => {
  test("leads each active alert with plain-English handling state, summary with muted rule ID, and linked fix item or warning", () => {
    const data = makePopulatedControlRoom().alerts;
    const { container } = render(<AlertsHandlingPage data={data} />);

    expect(screen.getByRole("heading", { name: "Alerts & Handling", level: 1 })).toBeTruthy();
    expect(container.textContent).not.toMatch(BANNED_JARGON);

    const card1 = container.querySelector('[data-alert-id="alert-1"]')!;
    expect(card1.textContent).toContain("Being fixed");
    expect(card1.textContent).toContain("Main test suite has stalled for 20 minutes");
    expect(card1.querySelector(".alerts-handling__rule.muted")?.textContent).toBe("gate-stall-rule");
    expect(within(card1 as HTMLElement).getByRole("link", { name: "Unstick main test suite runner" }).getAttribute("href")).toBe(
      "/item/item-fix-stall",
    );

    const card2 = container.querySelector('[data-alert-id="alert-2"]')!;
    expect(card2.textContent).toContain("Fix queued");

    const card3 = container.querySelector('[data-alert-id="alert-3"]')!;
    expect(card3.textContent).toContain("Triaging");
    expect(card3.textContent).toContain("No fix item linked");

    const card4 = container.querySelector('[data-alert-id="alert-4"]')!;
    expect(card4.className).toContain("alerts-handling__card--unhandled");
    expect(card4.textContent).toContain("Unhandled · 2h 15m");
    expect(card4.textContent).toContain("No fix item linked");

    // Three-way status encoding on every handling badge
    for (const badge of container.querySelectorAll(".alerts-handling__state")) {
      expect(badge.querySelector("svg.state-glyph")).not.toBeNull();
    }
  });

  test("renders explicit empty and absent states", () => {
    render(
      <AlertsHandlingPage
        data={{ absent: false, active: 0, being_fixed: 0, fix_queued: 0, triaging: 0, unhandled: 0, rows: [] }}
      />,
    );
    expect(screen.getByText("No active alerts — all watch checks are clear.")).toBeTruthy();
    cleanup();

    render(
      <AlertsHandlingPage
        data={{ absent: true, active: 0, being_fixed: 0, fix_queued: 0, triaging: 0, unhandled: 0, rows: [] }}
      />,
    );
    expect(screen.getByRole("alert").textContent).toContain("Alerts unavailable");
  });

  test("App routes /alerts to Alerts & Handling using /api/v1/control-room", async () => {
    window.history.replaceState(null, "", "/alerts");
    vi.stubGlobal("WebSocket", SilentSocket);
    const crData = makePopulatedControlRoom();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path = new URL(String(input), "http://localhost").pathname;
        switch (path) {
          case "/api/v1/snapshot":
            return new Response(JSON.stringify(envelope(snapshotData)));
          case "/api/v1/passes":
            return new Response(JSON.stringify(envelope([])));
          case "/api/v1/control-room":
            return new Response(JSON.stringify(envelope(crData)));
          default:
            throw new Error(`Unexpected route: ${input}`);
        }
      }),
    );

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <App />
      </QueryClientProvider>,
    );

    await screen.findByRole("heading", { name: "Alerts & Handling", level: 1 });
    expect(await screen.findByText("Unstick main test suite runner")).toBeTruthy();
    expect(screen.getByText("Unhandled · 2h 15m")).toBeTruthy();
  });

  test("renders Top-25 milestone mix and selectable 2h/6h/24h landed velocity on Pulse linking to /queue with zero tables", () => {
    const data = makePopulatedControlRoom({
      queue_front: {
        limit: 25,
        top_n: 25,
        total_in_queue: 34,
        by_milestone: [
          { milestone: "M1", count: 12, queued: 8, running: 2, blocked: 2 },
          { milestone: "M2", count: 9, queued: 7, running: 1, blocked: 1 },
          { milestone: "Fixers", count: 4, queued: 3, running: 1, blocked: 0 },
        ],
      },
      landed_velocity: {
        "2h": {
          window: "2h",
          total_landed: 2,
          partial: false,
          sample_size: 2,
          by_milestone: [{ milestone: "M1", count: 2, features: 2, fixes: 0, docs: 0, maintenance: 0 }],
        },
        "6h": {
          window: "6h",
          total_landed: 5,
          partial: false,
          sample_size: 5,
          by_milestone: [
            { milestone: "M1", count: 3, features: 3, fixes: 0, docs: 0, maintenance: 0 },
            { milestone: "Fixers", count: 2, features: 0, fixes: 2, docs: 0, maintenance: 0 },
          ],
        },
        "24h": {
          window: "24h",
          total_landed: 11,
          partial: true,
          sample_size: 11,
          by_milestone: [
            { milestone: "M1", count: 6, features: 5, fixes: 0, docs: 1, maintenance: 0 },
            { milestone: "M2", count: 3, features: 2, fixes: 0, docs: 1, maintenance: 0 },
            { milestone: "Fixers", count: 2, features: 0, fixes: 2, docs: 0, maintenance: 0 },
          ],
        },
      },
    });
    const { container } = render(<Home controlRoom={data} snapshot={snapshotData} />);
    expect(container.querySelectorAll("table")).toHaveLength(0);

    const card = screen.getByRole("article", { name: "Queue Front & Velocity" });
    expect(within(card).getByRole("link", { name: /Queue Front & Velocity/ }).getAttribute("href")).toBe("/queue");
    expect(card.textContent).toContain("Top-25 front (25/34)");
    expect(card.textContent).toContain("12 M1");
    expect(card.textContent).toContain("9 M2");
    expect(card.textContent).toContain("4 Fixers");
    expect(card.textContent).toContain("11 landed (24h)");

    fireEvent.click(within(card).getByRole("button", { name: "6h" }));
    expect(card.textContent).toContain("5 landed (6h)");
    expect(card.textContent).toContain("2 Fixers");

    fireEvent.click(within(card).getByRole("button", { name: "2h" }));
    expect(card.textContent).toContain("2 landed (2h)");
    expect(card.textContent).toContain("2 M1");
    expect(card.textContent).not.toContain("2 Fixers");
  });
});
