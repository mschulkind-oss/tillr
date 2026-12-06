import { cleanup, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { Home, LoopSummary } from "../src/components/Home";
import { ENTITY_KINDS, EntityLink } from "../src/components/EntityLink";
import type { ControlRoomData } from "../src/models/types";
import { snapshotData } from "./fixtures";

const now = Date.now();
const drain = { ...snapshotData.drain_summary, session_grace_ms: 5000,
  session: { session_id: "session-a", started_at_ms: now - 60000, refreshed_at_ms: now,
    next_pass_at_ms: now + 10000, ended_at_ms: now }, last_stop_reason: "queue-drained" };
const passes = [
  { dispatched_at_ms: now - 10000, decisions: [{ item_id: "item-cause", place: 1, action: "hold", reason: "gate-failed" }], stop: "queue-drained", detail: "nothing dispatchable" },
  { dispatched_at_ms: now - 5000, decisions: [{ item_id: "item-owner", place: 2, action: "dispatch", reason: "ready" }], stop: "moves", detail: "one dispatched" },
];
afterEach(cleanup);

test("one entity component links all nine kinds, including missing references", () => {
  expect(ENTITY_KINDS).toEqual(["item", "run", "pass", "lane", "check", "landing", "doc", "question", "alert"]);
  const { container } = render(<>{ENTITY_KINDS.map(kind => <EntityLink key={kind} kind={kind} id="missing / id" title="Title" />)}</>);
  for (const kind of ENTITY_KINDS) expect(container.querySelector(`[data-entity-kind="${kind}"]`)?.getAttribute("href")).toBe(`/${kind}/missing%20%2F%20id`);
  expect(container.querySelectorAll("svg")).toHaveLength(9);
});

test("loop summary uses snapshot session and newest pass, not active runs or old stop detail", () => {
  const { container } = render(<LoopSummary drain={drain} passes={passes} now={now} />);
  expect(container.textContent).toContain("stopped");
  expect(container.textContent).toContain("one dispatched");
  expect(container.textContent).not.toContain("nothing dispatchable");
  expect(container.textContent).toContain("1 dispatched · 0 held");
  expect(screen.getByRole("link", { name: "session-a" }).getAttribute("href")).toBe("/passes?session=session-a");
});

test.each([
  [null, true, "not known"],
  [{ ...drain.session, ended_at_ms: null }, true, "moving"],
  [{ ...drain.session, ended_at_ms: null, next_pass_at_ms: now - 6000 }, false, "not known"],
])("loop state follows the server's heartbeat verdict", (session, active, word) => {
  const { container } = render(<LoopSummary drain={{ ...drain, active, session }} now={now} />);
  expect(container.querySelector(".loop-summary__state")?.textContent).toContain(word);
});

test.each([true, false])("old stop note is hidden only with a live session: %s", (live) => {
  const session = { ...drain.session, ended_at_ms: null, next_pass_at_ms: live ? now + 10000 : now - 6000 };
  const { container } = render(<LoopSummary drain={{ ...drain, active: live, session, stop_note: "stale stop record — newer run exists" }} now={now} />);
  expect(container.textContent?.includes("stale stop record")).toBe(!live);
  if (live) {
    expect(container.textContent).toContain(new Date(session.started_at_ms).toLocaleString());
    expect(container.textContent).toContain(new Date(session.refreshed_at_ms).toLocaleString());
    expect(container.textContent).not.toContain("queue-drained");
  }
});

test("quoted stop detail links item identities instead of leaking plain-text IDs", () => {
  const row = { ...passes[0], detail: "nothing dispatchable: item_042 held behind item-missing", decisions: [{ item_id: "item_042", place: 1, action: "hold", reason: "blocked" }] };
  const { container } = render(<LoopSummary drain={drain} passes={[row]} now={now} />);
  for (const id of ["item_042", "item-missing"]) {
    const walker = document.createTreeWalker(container, NodeFilter.SHOW_TEXT);
    while (walker.nextNode()) if (walker.currentNode.textContent?.includes(id)) expect(walker.currentNode.parentElement?.closest(".entity-link")).not.toBeNull();
  }
  expect(container.querySelector("q")?.textContent).toBe(row.detail);
});

test.each([
  ["queue-drained", "after a hold moves"],
  ["lanes-leased", "tillr run release"],
  ["operator-stop", "operator wants"],
  ["host-boundary-violation", "do not retry"],
  ["stalled", "watchdog observations"],
  ["gate-stall-rerun", "fewer gates"],
  ["gate-stalled", "clear the item fault"],
  ["gate-harness-error", "repair the gate harness"],
  ["fault", "recover the missing stop explanation"],
  ["future-stop", "updates the reader for this stop reason"],
])("restart guidance is specific to %s", (reason, guidance) => {
  const { container } = render(<LoopSummary drain={{ ...drain, last_stop_reason: reason }} passes={passes} now={now} />);
  expect(container.querySelector(".loop-summary__state")?.textContent).toContain(guidance);
});

function makeControlRoom(overrides: Partial<ControlRoomData> = {}): ControlRoomData {
  return {
    generated_at: "2026-12-06T12:00:00Z",
    empty: false,
    trunk: { state: "green", failing_checks: [] },
    capacity: {
      available: true,
      partial: false,
      lane_cap: 4,
      active_ordinary: 2,
      active_express: 1,
      idle_reasons: { dependency_wait: 1, owner_wait: 1 },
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
      before_first_skip: 3,
      current_milestone_ready: 5,
      total_queue_ready: 8,
      held_on_open_rulings: 1,
      current_milestone: "M2",
      highest_impact_blocker: {
        item_id: "item-block-1",
        item_title: "Decide gate timeout policy",
        question_id: "OQ-42",
        impact_count: 4,
        vantage_url: "https://vantage.example/oq/OQ-42",
      },
      vantage_unavailable: false,
    },
    active_work: {
      active_runs: 3,
      by_milestone: { M2: 2, M3: 1 },
      by_category: { feature: 2, fix: 1 },
    },
    throughput: [
      {
        window: "1h",
        landings_total: 1,
        landings_feature: 1,
        landings_fix: 0,
        landings_doc: 0,
        landings_maintenance: 0,
        items_added: 2,
        queue_start: 7,
        queue_now: 8,
        net_queue_change: 1,
        sample_size: 1,
        partial: true,
      },
      {
        window: "24h",
        landings_total: 5,
        landings_feature: 3,
        landings_fix: 1,
        landings_doc: 1,
        landings_maintenance: 0,
        items_added: 3,
        queue_start: 10,
        queue_now: 8,
        net_queue_change: -2,
        sample_size: 5,
        partial: false,
      },
      {
        window: "48h",
        landings_total: 8,
        landings_feature: 5,
        landings_fix: 2,
        landings_doc: 1,
        landings_maintenance: 0,
        items_added: 8,
        queue_start: 8,
        queue_now: 8,
        net_queue_change: 0,
        sample_size: 8,
        partial: false,
      },
      {
        window: "7d",
        landings_total: 20,
        landings_feature: 12,
        landings_fix: 5,
        landings_doc: 3,
        landings_maintenance: 0,
        items_added: 18,
        queue_start: 10,
        queue_now: 8,
        net_queue_change: -2,
        sample_size: 20,
        partial: false,
      },
    ],
    queue_trends: {},
    efficiency: [
      {
        window: "24h",
        gate_cpu_median_ms: { value: 2500, sample_size: 5, partial: false },
        over_budget_rate: { value: 0.125, sample_size: 5, partial: false },
        spend_goodput: { value: 0.875, sample_size: 5, partial: false },
        wheel_spin_rate: { value: 0.05, sample_size: 5, partial: false },
        rebase_rejudge_contention: { count: 2, sample_size: 5, partial: false },
        sample_size: 5,
        partial: false,
      },
      {
        window: "7d",
        gate_cpu_median_ms: { value: 90_000, sample_size: 20, partial: true },
        over_budget_rate: { value: null, sample_size: 0, partial: true },
        spend_goodput: { value: 0.9, sample_size: 20, partial: false },
        wheel_spin_rate: { value: 0.02, sample_size: 20, partial: false },
        rebase_rejudge_contention: { count: 4, sample_size: 20, partial: false },
        sample_size: 20,
        partial: true,
      },
    ],
    hosted_ci: [],
    anomalies: [],
    ...overrides,
  };
}

test("Pulse renders loading and refusal states cleanly", () => {
  const { container, rerender } = render(<Home />);
  expect(screen.getByRole("heading", { name: "Pulse", level: 1 })).toBeTruthy();
  expect(screen.getByRole("status").textContent).toContain("Reading control room");

  rerender(<Home controlRoomError={Object.assign(new Error("store is locked"), { code: "store-unreadable" })} />);
  expect(container.querySelector('[data-refusal="store-unreadable"]')?.textContent).toContain("store is locked");
});

test("Pulse renders healthy empty copy without NaN on fresh/empty stores", () => {
  const emptyData = makeControlRoom({
    empty: true,
    trunk: { state: "unknown", failing_checks: [] },
    capacity: {
      available: true,
      partial: false,
      lane_cap: 2,
      active_ordinary: 0,
      active_express: 0,
      idle_reasons: { no_eligible_work: 2 },
    },
    oq_runway: {
      before_first_skip: 0,
      current_milestone_ready: 0,
      total_queue_ready: 0,
      held_on_open_rulings: 0,
      highest_impact_blocker: null,
      vantage_unavailable: false,
    },
    active_work: { active_runs: 0, by_milestone: {}, by_category: {} },
    throughput: [],
    efficiency: [],
  });
  const { container } = render(<Home controlRoom={emptyData} />);
  expect(container.textContent).toContain("Queue is empty; 0 active lanes; no landings in the last 24h.");
  expect(container.textContent).toContain("Nothing waiting on you.");
  expect(container.textContent).toContain("No throughput history yet.");
  expect(container.textContent).toContain("No efficiency metrics yet.");
  expect(container.textContent).not.toContain("NaN");
});

test("Pulse renders System Health Row cards, three-way status encoding, hosted CI chips, and alarm state", () => {
  const data = makeControlRoom({
    trunk: { state: "red", red_sha: "abcdef1234567", failing_checks: ["go-test-tillr", "observatory-web"] },
    hosted_ci: [
      { target: "main", workflow: "ci.yml", configured: true, conclusion: "success", in_flight_commits: 0, url: "" },
      { target: "release", workflow: "nightly.yml", configured: true, conclusion: "failure", in_flight_commits: 0, url: "" },
      { target: "canary", workflow: "canary.yml", configured: true, conclusion: "", in_flight_commits: 0, url: "" },
    ],
    alerts: {
      absent: false,
      active: 3,
      being_fixed: 1,
      fix_queued: 1,
      triaging: 0,
      unhandled: 1,
      rows: [],
    },
  });
  const { container } = render(<Home controlRoom={data} snapshot={snapshotData} />);
  const health = screen.getByRole("region", { name: "System Health" });

  // Trunk & Push: red status (color/data-status, symbol, word), failing checks, hosted CI chips
  const trunkCard = within(health).getByRole("link", { name: /Trunk & Push/i });
  expect(trunkCard.getAttribute("href")).toBe("/trunk");
  expect(trunkCard.className).toContain("pulse-card--alarm");
  expect(trunkCard.querySelector('[data-status="alarm"]')?.textContent).toContain("Red");
  expect(trunkCard.querySelector('[data-status="alarm"] svg')).not.toBeNull();
  expect(trunkCard.textContent).toContain("Failing: go-test-tillr, observatory-web (abcdef1)");
  expect(trunkCard.textContent).toContain("CI: passing (ci.yml)");
  expect(trunkCard.textContent).toContain("CI: failing (nightly.yml)");
  expect(trunkCard.textContent).toContain("CI: pending (canary.yml)");

  // Capacity & Bottleneck: Active / Cap and idle breakdown
  const capCard = within(health).getByRole("link", { name: /Capacity & Bottleneck/i });
  expect(capCard.getAttribute("href")).toBe("/queue");
  expect(capCard.textContent).toContain("2 / 4 active · 1 express");
  expect(capCard.textContent).toContain("1 dependency wait · 1 owner wait");

  // Alerts & Backends: turns red when any alert is unhandled
  const alertsCard = within(health).getByRole("link", { name: /Alerts & Backends/i });
  expect(alertsCard.getAttribute("href")).toBe("/alerts");
  expect(alertsCard.getAttribute("data-unhandled-alerts")).toBe("true");
  expect(alertsCard.className).toContain("pulse-card--alarm");
  expect(alertsCard.textContent).toContain("1 Unhandled");
  expect(alertsCard.textContent).toContain("3 active: 1 being fixed, 1 fix queued, 0 triaging, 1 unhandled");
  expect(container.querySelectorAll(".pulse-ci-chip")).toHaveLength(3);
});

test("Pulse Attention Row shows OQ Runway, Vantage-unavailable warning, highest-impact blocker, and anomalies", () => {
  const data = makeControlRoom({
    oq_runway: {
      before_first_skip: 0,
      current_milestone_ready: 0,
      total_queue_ready: 0,
      held_on_open_rulings: 0,
      highest_impact_blocker: null,
      vantage_unavailable: true,
    },
    anomalies: [
      {
        class: "stalled-run",
        severity: "high",
        headline: "Run stalled for 25m",
        target_kind: "run",
        target_id: "run-9",
        deep_link: "/run/run-9",
      },
    ],
  });
  const { rerender } = render(<Home controlRoom={data} vantageBaseUrl="https://vantage.local" />);
  const attention = screen.getByRole("region", { name: "Attention" });

  expect(within(attention).getByRole("alert").textContent).toContain("Vantage index could not be read");
  expect(attention.textContent).not.toContain("Nothing waiting on you.");
  const vantageLink = within(attention).getByRole("link", { name: "Open Vantage ↗" });
  expect(vantageLink.getAttribute("href")).toBe("https://vantage.local");
  expect(vantageLink.getAttribute("target")).toBe("_blank");

  const anomalyLink = within(attention).getByRole("link", { name: /Run stalled for 25m/i });
  expect(anomalyLink.getAttribute("href")).toBe("/run/run-9");
  expect(attention.textContent).toContain("1 Anomaly");

  rerender(<Home controlRoom={makeControlRoom()} />);
  const blockerLink = screen.getByRole("link", { name: "Decide gate timeout policy" });
  expect(blockerLink.getAttribute("href")).toBe("/item/item-block-1");
  expect(screen.getByRole("region", { name: "Attention" }).textContent).toContain("OQ-42 (4 held)");
});

test("Pulse Outcomes Row renders Throughput & Queue grid and Speed & Efficiency across windows", () => {
  const data = makeControlRoom();
  render(<Home controlRoom={data} />);
  const outcomes = screen.getByRole("region", { name: "Outcomes" });

  const grid = within(outcomes).getByRole("grid", { name: "Throughput and queue by window" });
  expect(grid.textContent).toContain("1h");
  expect(grid.textContent).toContain("24h");
  expect(grid.textContent).toContain("48h");
  expect(grid.textContent).toContain("7d");
  expect(grid.textContent).toContain("7 → 8 (+1)");
  expect(grid.textContent).toContain("10 → 8 (-2)");

  const perfCard = within(outcomes).getByRole("link", { name: /Speed & Efficiency/i });
  expect(perfCard.getAttribute("href")).toBe("/performance");
  expect(perfCard.textContent).toContain("2.5s");
  expect(perfCard.textContent).toContain("12.5%");
  expect(perfCard.textContent).toContain("1.5m");
  expect(perfCard.textContent).toContain("—");
});
