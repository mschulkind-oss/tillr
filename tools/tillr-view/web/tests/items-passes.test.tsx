import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, expect, test } from "vitest";
import { foldPasses, ItemsView, PassesView } from "../src/components/ItemsPasses";
import type { LandingRow, MilestoneBurndownSeries, PassRow, SnapshotData, WaitingRow } from "../src/models/types";
import { snapshotData } from "./fixtures";

afterEach(() => { cleanup(); window.history.replaceState(null, "", "/"); });
const rows: WaitingRow[] = [
  { place: 2, item_id: "item-b", class: "ready", where: "queue", why: "ready", mover: "next pass", since: "today", class_source: "rule" },
  { place: 1, item_id: "item-a", class: "needs you", where: "queue", why: "question-open", mover: "OQ-1", since: "yesterday", class_source: "rule" },
];
const pass = (ms: number, reason = "blocked"): PassRow => ({ dispatched_at_ms: ms, decisions: [{ item_id: "item-a", place: 1, action: "hold", reason }] });
function route(hash: string) { window.history.replaceState(null, "", hash); }

test("items waiting table reports who changed the graph and node counts", () => {
  route("/items?state=unlanded");
  const waiting = [{ ...rows[0], graph_changes: ["graph changed by open (plan-run): 4 → 5 nodes"] }];
  render(<ItemsView waiting={waiting} snapshot={snapshotData} />);
  expect(screen.getByText("graph changed by open (plan-run): 4 → 5 nodes")).toBeTruthy();
});

test("Pass filters say what they do and offer only recorded actions", () => {
  route("/passes?range=all");
  render(<PassesView passes={[pass(1000), { dispatched_at_ms: 2000, decisions: [{ item_id: "item-b", place: 2, action: "dispatch", reason: "ready" }] }]} />);
  const actions = screen.getByLabelText("Action");
  expect(actions.tagName).toBe("SELECT");
  expect([...actions.querySelectorAll("option")].map(option => option.value)).toEqual(["", "dispatch", "hold"]);
  expect(screen.getByLabelText("Item").getAttribute("title")).toContain("touched");
  fireEvent.change(screen.getByLabelText("Item"), { target: { value: "item-b" } });
  expect(screen.getAllByTestId("pass-group")).toHaveLength(1);
  expect(screen.getByLabelText("show passes where nothing moved")).toBeTruthy();
});

test("Queue tabs and milestone filters persist in the URL on cold mount", () => {
  route("/queue");
  const view = render(<ItemsView waiting={rows} snapshot={snapshotData} />);
  expect(screen.getAllByRole("row")).toHaveLength(3);
  fireEvent.click(screen.getByRole("tab", { name: "Owner-Blocked" }));
  expect(new URLSearchParams((window.location.pathname + window.location.search).split("?")[1]).get("tab")).toBe("owner-blocked");
  view.unmount();
  render(<ItemsView waiting={rows} snapshot={snapshotData} vantageBaseUrl="https://vantage.example" />);
  expect(screen.getByRole("tab", { name: "Owner-Blocked" }).getAttribute("aria-selected")).toBe("true");
  expect(screen.getByRole("link", { name: "Open in Vantage ↗" }).getAttribute("href")).toBe("https://vantage.example/questions");
  expect(screen.getAllByRole("row")).toHaveLength(2);
  fireEvent.click(screen.getByRole("tab", { name: "Recently Landed" }));
  expect((window.location.pathname + window.location.search)).toContain("tab=landed");
});

test("Queue shows plain-English Running state for active worker", () => {
  route("/queue");
  const worker = { ...rows[0], item_id: "item-live", position: "running", class: "moving", where: "lane", class_source: "planner",
    why: "running", human_phrase: "Running in lane", mover: "worker" };
  render(<ItemsView waiting={[worker]} />);
  const row = within(screen.getByRole("row", { name: /item-live/ }));
  expect(row.getByRole("cell", { name: "Running" })).toBeTruthy();
  expect(row.getByRole("cell", { name: "Running in lane" })).toBeTruthy();
  fireEvent.click(screen.getByRole("tab", { name: "Blocked / Stuck" }));
  expect(screen.queryByRole("row", { name: /item-live/ })).toBeNull();
});

test("Queue renders plain-English Waiting state and human_phrase skip reason", () => {
  route("/queue");
  const held = { ...rows[0], class: "waits on the loop", why: "not yet planned", human_phrase: "Waiting for next planning cycle", mover: "loop" };
  render(<ItemsView waiting={[held]} snapshot={snapshotData} />);
  expect(screen.getByRole("cell", { name: "Waiting" })).toBeTruthy();
  expect(screen.getByRole("cell", { name: "Waiting for next planning cycle" })).toBeTruthy();
});

test("Passes fold consecutive identical answers independent of decision order, not separated matches", () => {
  route("/passes?range=all");
  const a = pass(4000), b = pass(3000), c = pass(2000, "ready"), d = pass(1000);
  render(<PassesView passes={[d, c, b, a]} />);
  const groups = screen.getAllByTestId("pass-group");
  expect(groups).toHaveLength(3);
  expect(groups[0].textContent).toContain("×2 passes");
  expect(groups[0].querySelector("details")?.open).toBe(true);
  expect(groups[1].querySelector("details")?.open).toBe(true);
  expect(groups[2].querySelector("details")?.open).toBe(false);
  expect(groups[1].textContent).toContain("changed:");
});

test.each(["items", "passes"])("%s keeps arrivals behind newer while scrolled and supports row keys", kind => {
  const start = `/${kind}${kind === "passes" ? "?range=all" : "?state=unlanded"}`;
  route(start);
  const view = render(kind === "items" ? <ItemsView waiting={rows} snapshot={snapshotData} /> : <PassesView passes={[pass(2000), pass(1000, "ready")]} />);
  const list = screen.getByTestId("stable-list");
  fireEvent.scroll(list, { target: { scrollTop: 200 } });
  view.rerender(kind === "items" ? <ItemsView waiting={[...rows, { ...rows[0], item_id: "item-new", place: 1, class: "needs you" }]} snapshot={snapshotData} /> : <PassesView passes={[pass(3000, "new"), pass(2000), pass(1000, "ready")]} />);
  expect(screen.getByRole("button", { name: "1 newer ↑" })).toBeTruthy();
  expect(list.textContent).not.toContain(kind === "items" ? "item-new" : "19700101T000003Z");
  fireEvent.keyDown(window, { key: "j" });
  expect(list.querySelector('[data-focused="true"]')).toBeTruthy();
  fireEvent.keyDown(window, { key: "j" });
  fireEvent.keyDown(window, { key: "k" });
  const focused = list.querySelector('[data-focused="true"]')!;
  const href = within(focused as HTMLElement).getAllByRole("link")[0].getAttribute("href");
  fireEvent.keyDown(window, { key: "Enter" });
  expect((window.location.pathname + window.location.search)).toBe(href);
  // A navigation re-renders at once and changes the list's scope, so the held arrival is
  // accepted as it would be when the screen is left; walk again from the list.
  route(start);
  fireEvent(window, new Event("popstate"));
  expect(screen.queryByRole("button", { name: "1 newer ↑" })).toBeNull();
  fireEvent.keyDown(window, { key: "]" });
  const first = window.location.pathname + window.location.search;
  expect(first).not.toBe(start);
  route(start);
  fireEvent(window, new Event("popstate"));
  fireEvent.keyDown(window, { key: "u" });
  expect((window.location.pathname + window.location.search)).toBe("/");
});

test("focused rows also hold arrivals, and typing does not navigate", () => {
  route("/queue");
  const view = render(<ItemsView waiting={rows} snapshot={snapshotData} />);
  fireEvent.keyDown(window, { key: "j" });
  view.rerender(<ItemsView waiting={[{ ...rows[0], item_id: "item-new", place: 1 }, ...rows]} snapshot={snapshotData} />);
  expect(screen.getByRole("button", { name: "1 newer ↑" })).toBeTruthy();
  fireEvent.keyDown(screen.getByLabelText("Sort"), { key: "u" });
  expect((window.location.pathname + window.location.search)).toContain("/queue");
});

test("folding compares full answers, ignores decision order and keeps session boundaries", () => {
  const a = pass(4000);
  a.decisions.push({ item_id: "item-b", place: 2, action: "dispatch", reason: "ready", lane_id: "lane-1", run_id: "run-1" });
  const b = { ...a, dispatched_at_ms: 3000, decisions: [...a.decisions].reverse() };
  const c = { ...b, dispatched_at_ms: 2000, session_id: "other-session" };
  expect(foldPasses([c, a, b]).map(group => group.count)).toEqual([2, 1]);
});

test("arrivals at the top appear immediately and landed uses the snapshot", () => {
  route("/queue");
  const view = render(<ItemsView waiting={rows} snapshot={snapshotData} />);
  view.rerender(<ItemsView waiting={[...rows, { ...rows[0], item_id: "item-new" }]} snapshot={snapshotData} />);
  expect(screen.getByRole("link", { name: "item-new" })).toBeTruthy();
  expect(screen.queryByRole("button", { name: /newer/ })).toBeNull();
  cleanup();
  route("/queue?tab=landed");
  render(<ItemsView waiting={rows} snapshot={{ ...snapshotData, items: [{ ...snapshotData.items[0], item_id: "item-landed", title: "Landed control room card", projected_state: { state: "landed", raw_state: "landed" } }] }} />);
  expect(screen.getByRole("link", { name: "Landed control room card" })).toBeTruthy();
  expect(screen.getByText("item-landed")).toBeTruthy();
  expect(screen.queryByRole("link", { name: "item-a" })).toBeNull();
});

test("the actual shell scrollport holds arrivals and acceptance resets it", () => {
  route("/items?state=unlanded");
  const view = render(<div className="observatory-shell"><ItemsView waiting={rows} snapshot={snapshotData} /></div>);
  const shell = view.container.firstElementChild!;
  fireEvent.scroll(shell, { target: { scrollTop: 200 } });
  view.rerender(<div className="observatory-shell"><ItemsView waiting={[...rows, { ...rows[0], item_id: "item-new" }]} snapshot={snapshotData} /></div>);
  expect(screen.queryByRole("link", { name: "item-new" })).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "1 newer ↑" }));
  expect(shell.scrollTop).toBe(0);
});

test("removal-only updates offer acceptance rather than retaining stale rows forever", () => {
  route("/items");
  const view = render(<ItemsView waiting={[rows[1]]} snapshot={snapshotData} />);
  fireEvent.keyDown(window, { key: "j" });
  expect(document.activeElement?.getAttribute("data-focused")).toBe("true");
  view.rerender(<ItemsView waiting={[]} snapshot={snapshotData} />);
  fireEvent.click(screen.getByRole("button", { name: "1 updates ↑" }));
  expect(screen.queryByRole("link", { name: "item-a" })).toBeNull();
});

test("all history explicitly offers older pages even when the loaded filters match nothing", () => {
  route("/passes?range=all&item=older-item");
  let requested = false;
  render(<PassesView passes={[pass(1000)]} more onOlder={() => { requested = true; }} />);
  expect(screen.getByText(/filters search the loaded history/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Load older passes" }));
  expect(requested).toBe(true);
});

test("read refusals are not empty lists", () => {
  render(<ItemsView error={new Error("waiting locked")} />);
  expect(screen.getByRole("alert").textContent).toContain("waiting locked");
  cleanup();
  render(<PassesView error={new Error("passes locked")} />);
  expect(screen.getByRole("alert").textContent).toContain("passes locked");
});


test("filtered Queue rows keep their true places with gaps", () => {
 route("/queue");
 const waiting = [
  { ...rows[0], item_id: "item-first", place: 1, class: "ready" },
  { ...rows[0], item_id: "item-hidden", place: 2, class: "needs you" },
  { ...rows[0], item_id: "item-third", place: 3, class: "ready" },
 ];
 const snap = {
  ...snapshotData,
  items: [
   { ...snapshotData.items[0], item_id: "item-first", title: "First item", category: "feature", roadmap_milestone: "M1", place: 1, projected_state: { state: "waiting", raw_state: "in-queue" } },
   { ...snapshotData.items[0], item_id: "item-hidden", title: "Hidden item", category: "fix", roadmap_milestone: "M2", place: 2, projected_state: { state: "blocked", raw_state: "in-queue" } },
   { ...snapshotData.items[0], item_id: "item-third", title: "Third item", category: "doc", roadmap_milestone: "M1", place: 3, projected_state: { state: "waiting", raw_state: "in-queue" } },
  ],
 };
 const { container } = render(<ItemsView waiting={waiting} snapshot={snap} />);
 fireEvent.click(screen.getByRole("button", { name: /M1/ }));
 expect(Array.from(container.querySelectorAll("tbody tr")).map(row => row.querySelector("td")?.textContent)).toEqual(["1", "3"]);
 expect(screen.getByRole("columnheader", { name: "#" })).toBeTruthy();
 expect(container.querySelector(".queue-unranked")).toBeNull();
});

test("Milestone Burn-Down Strip groups by roadmap_milestone in roadmap order plus Fixers, Requests, and Unmilestoned", () => {
 route("/queue");
 const now = Date.now();
 const snap = {
  ...snapshotData,
  items: [
   { ...snapshotData.items[0], item_id: "i1", title: "Build M1 feature", category: "feature", roadmap_milestone: "M1", place: 1, updated_at_ms: now, projected_state: { state: "running", raw_state: "in-queue" } },
   { ...snapshotData.items[0], item_id: "i2", title: "Landed M1 doc", category: "doc", roadmap_milestone: "M1", updated_at_ms: now - 1000, projected_state: { state: "landed", raw_state: "landed" } },
   { ...snapshotData.items[0], item_id: "i3", title: "M2 blocked work", category: "maintenance", roadmap_milestone: "M2", place: 2, updated_at_ms: now, projected_state: { state: "blocked", raw_state: "in-queue" } },
   { ...snapshotData.items[0], item_id: "f1", title: "Fix trunk test", category: "fix", roadmap_milestone: "Fixer", place: 3, updated_at_ms: now, projected_state: { state: "waiting", raw_state: "in-queue" } },
   { ...snapshotData.items[0], item_id: "r1", title: "Owner request", category: "feature", roadmap_milestone: "Request", place: 4, updated_at_ms: now, projected_state: { state: "waiting", raw_state: "in-queue" } },
   { ...snapshotData.items[0], item_id: "u1", title: "Unmilestoned task", category: "maintenance", roadmap_milestone: "", place: 5, updated_at_ms: now, projected_state: { state: "waiting", raw_state: "in-queue" } },
  ],
 };
 const waiting = [
  { ...rows[0], item_id: "i1", place: 1, class: "moving", human_phrase: "Running in lane" },
  { ...rows[0], item_id: "i3", place: 2, class: "waits on work", human_phrase: "Waiting on prerequisite" },
  { ...rows[0], item_id: "f1", place: 3, class: "ready", human_phrase: "Ready to run" },
  { ...rows[0], item_id: "r1", place: 4, class: "ready", human_phrase: "Ready to run" },
  { ...rows[0], item_id: "u1", place: 5, class: "ready", human_phrase: "Ready to run" },
 ];
 const { container } = render(<ItemsView waiting={waiting} snapshot={snap} />);
 const strip = screen.getByRole("region", { name: "Milestone Burn-Down" });
 const names = Array.from(strip.querySelectorAll(".queue-milestone__name")).map(el => el.textContent);
 expect(names).toEqual(["M1", "M2", "Fixers", "Requests", "Unmilestoned"]);
 expect(strip.textContent).toContain("1 running");
 expect(strip.textContent).toContain("1 landed (24h)");
 expect(screen.getByRole("link", { name: "Build M1 feature" })).toBeTruthy();
 expect(screen.getAllByText("Feature").length).toBeGreaterThan(0);
 expect(screen.getAllByText("Maintenance").length).toBeGreaterThan(0);
 expect(screen.getByText("Waiting on prerequisite")).toBeTruthy();
 for (const jargon of ["unobserved_seam", "settling", "epistemic_state", "lane_copy", "operator_next"]) {
  expect(container.textContent).not.toContain(jargon);
 }
});

test("Queue & Priorities renders Milestone Burndown Chart with remaining vs completed lines and window toggle", () => {
 route("/queue");
 const burndown: Record<string, MilestoneBurndownSeries> = {
  "24h": {
   window: "24h",
   partial: false,
   sample_size: 4,
   milestones: [
    {
     milestone: "M1",
     buckets: [
      { start_ms: 1000, end_ms: 2000, remaining: 3, completed: 0 },
      { start_ms: 2000, end_ms: 3000, remaining: 2, completed: 1 },
      { start_ms: 3000, end_ms: 4000, remaining: 2, completed: 1 },
      { start_ms: 4000, end_ms: 5000, remaining: 1, completed: 2 },
     ],
    },
    {
     milestone: "M2",
     buckets: [
      { start_ms: 1000, end_ms: 2000, remaining: 2, completed: 0 },
      { start_ms: 2000, end_ms: 3000, remaining: 2, completed: 0 },
      { start_ms: 3000, end_ms: 4000, remaining: 2, completed: 0 },
      { start_ms: 4000, end_ms: 5000, remaining: 2, completed: 0 },
     ],
    },
   ],
  },
  "7d": {
   window: "7d",
   partial: true,
   sample_size: 2,
   milestones: [
    {
     milestone: "M1",
     buckets: [
      { start_ms: 0, end_ms: 1000, remaining: 4, completed: 0 },
      { start_ms: 1000, end_ms: 2000, remaining: 1, completed: 3 },
     ],
    },
   ],
  },
 };

 render(<ItemsView waiting={rows} snapshot={snapshotData} milestoneBurndown={burndown} />);
 const section = screen.getByRole("region", { name: "Milestone Burndown Chart" });
 expect(section).toBeTruthy();
 const m1Chart = within(section).getByRole("img", { name: "M1 burndown chart (24h)" });
 expect(m1Chart.querySelector('[data-series="remaining"]')).toBeTruthy();
 expect(m1Chart.querySelector('[data-series="completed"]')).toBeTruthy();
 expect(within(section).getByRole("img", { name: "M2 burndown chart (24h)" })).toBeTruthy();
 expect(section.textContent).toContain("1 remaining · 2 completed");
 expect(section.textContent).toContain("2h active · 1h idle");
 expect(section.textContent).toContain("0h active · 3h idle");

 fireEvent.click(within(section).getByRole("button", { name: "7d" }));
 expect(within(section).getByRole("img", { name: "M1 burndown chart (7d)" })).toBeTruthy();
 expect(within(section).queryByRole("img", { name: "M2 burndown chart (7d)" })).toBeNull();
 expect(section.textContent).toContain("~");
});

test("Parallel Activity Heatmap renders time x milestone intensity on /queue, switches windows, and filters by milestone", () => {
 route("/queue");
 const t0 = Date.UTC(2026, 11, 6, 10, 0, 0);
 const t1 = Date.UTC(2026, 11, 6, 11, 0, 0);
 const snap = {
  ...snapshotData,
  items: [
   { ...snapshotData.items[0], item_id: "m1-a", title: "M1 work", roadmap_milestone: "M1", place: 1, projected_state: { state: "waiting", raw_state: "in-queue" } },
   { ...snapshotData.items[0], item_id: "m2-a", title: "M2 work", roadmap_milestone: "M2", place: 2, projected_state: { state: "waiting", raw_state: "in-queue" } },
  ],
 };
 const waiting = [
  { ...rows[0], item_id: "m1-a", place: 1, class: "ready" },
  { ...rows[0], item_id: "m2-a", place: 2, class: "ready" },
 ];
 const parallelHeatmap = {
  "24h": {
   window: "24h",
   bucket_ms: 3600000,
   partial: false,
   sample_size: 5,
   concurrent_buckets: 1,
   max_intensity: 1.5,
   max_peak_concurrent: 2,
   max_run_count: 2,
   buckets: [
    { start_ms: t0, end_ms: t1, active_milestones: 2 },
    { start_ms: t1, end_ms: t1 + 3600000, active_milestones: 1 },
   ],
   rows: [
    {
     milestone: "M1",
     total_runs: 3,
     peak_concurrent: 2,
     total_lane_ms: 5400000,
     cells: [
      { run_count: 2, peak_concurrent: 2, lane_ms: 5400000, intensity: 1.5 },
      { run_count: 1, peak_concurrent: 1, lane_ms: 1800000, intensity: 0.5 },
     ],
    },
    {
     milestone: "M2",
     total_runs: 2,
     peak_concurrent: 1,
     total_lane_ms: 3600000,
     cells: [
      { run_count: 2, peak_concurrent: 1, lane_ms: 3600000, intensity: 1.0 },
      { run_count: 0, peak_concurrent: 0, lane_ms: 0, intensity: 0 },
     ],
    },
   ],
  },
  "48h": {
   window: "48h",
   bucket_ms: 7200000,
   partial: true,
   sample_size: 8,
   concurrent_buckets: 2,
   max_intensity: 1.5,
   max_peak_concurrent: 2,
   max_run_count: 3,
   buckets: [{ start_ms: t0, end_ms: t0 + 7200000, active_milestones: 0 }],
   rows: [],
  },
  "7d": {
   window: "7d",
   bucket_ms: 21600000,
   partial: true,
   sample_size: 8,
   concurrent_buckets: 2,
   max_intensity: 1.5,
   max_peak_concurrent: 2,
   max_run_count: 3,
   buckets: [{ start_ms: t0, end_ms: t0 + 21600000, active_milestones: 0 }],
   rows: [],
  },
 };
 const { container } = render(<ItemsView waiting={waiting} snapshot={snap} parallelHeatmap={parallelHeatmap} />);
 const section = screen.getByRole("region", { name: "Parallel Activity Heatmap" });
 expect(section.textContent).toContain("5 runs · 1 concurrent windows · Peak 2 active");
 expect(section.querySelectorAll(".heatmap-cell--parallel").length).toBe(2);
 expect(section.querySelector('[data-level="4"]')).toBeTruthy();
 expect(section.querySelector('[data-level="0"]')).toBeTruthy();

 // Clicking M1 in the heatmap filters the queue to M1.
 const heatmapM1 = section.querySelector(".queue-heatmap__milestone")!;
 fireEvent.click(heatmapM1);
 expect(Array.from(container.querySelectorAll("tbody tr")).filter(tr => !tr.closest(".queue-heatmap")).map(r => r.getAttribute("data-row-id"))).toEqual(["m1-a"]);

 // Switching to 48h shows the 48h empty/partial series.
 fireEvent.click(screen.getByRole("button", { name: "48h" }));
 expect(section.textContent).toContain("8 runs · 2 concurrent windows · Peak 2 active");
 expect(section.textContent).toContain("Partial history");
 expect(section.textContent).toContain("No execution activity recorded in this window.");
});

test("Queue & Priorities displays Top-25 Queue Front by milestone and selectable 2h/6h/24h landed velocity", () => {
 const waiting: WaitingRow[] = [
  { item_id: "m1-a", place: 1, class: "ready", where: "queue", why: "ready", mover: "drain", since: "now", class_source: "rule" },
  { item_id: "m2-a", place: 2, class: "ready", where: "queue", why: "ready", mover: "drain", since: "now", class_source: "rule" },
 ];
 const snap: SnapshotData = {
  ...snapshotData,
  items: [
   { ...snapshotData.items[0], item_id: "m1-a", title: "M1 Item", roadmap_milestone: "M1", place: 1, updated_at_ms: 1_000 },
   { ...snapshotData.items[0], item_id: "m2-a", title: "M2 Item", roadmap_milestone: "M2", place: 2, updated_at_ms: 1_000 },
  ],
 };
 const queueFront = {
  limit: 25,
  top_n: 25,
  total_in_queue: 30,
  by_milestone: [
   { milestone: "M1", count: 15, queued: 10, running: 3, blocked: 2 },
   { milestone: "M2", count: 10, queued: 8, running: 1, blocked: 1 },
  ],
 };
 const landedVelocity = {
  "2h": {
   window: "2h",
   total_landed: 1,
   partial: false,
   sample_size: 1,
   by_milestone: [{ milestone: "M1", count: 1, features: 1, fixes: 0, docs: 0, maintenance: 0 }],
  },
  "6h": {
   window: "6h",
   total_landed: 3,
   partial: false,
   sample_size: 3,
   by_milestone: [
    { milestone: "M1", count: 2, features: 2, fixes: 0, docs: 0, maintenance: 0 },
    { milestone: "Fixers", count: 1, features: 0, fixes: 1, docs: 0, maintenance: 0 },
   ],
  },
  "24h": {
   window: "24h",
   total_landed: 6,
   partial: true,
   sample_size: 6,
   by_milestone: [
    { milestone: "M1", count: 3, features: 2, fixes: 0, docs: 1, maintenance: 0 },
    { milestone: "M2", count: 2, features: 2, fixes: 0, docs: 0, maintenance: 0 },
    { milestone: "Fixers", count: 1, features: 0, fixes: 1, docs: 0, maintenance: 0 },
   ],
  },
 };

 const { container } = render(<ItemsView waiting={waiting} snapshot={snap} queueFront={queueFront} landedVelocity={landedVelocity} />);
 const section = screen.getByRole("region", { name: "Top-25 Queue Front and Landed Velocity" });
 expect(section.textContent).toContain("Showing top 25 of 30 in queue");
 expect(section.textContent).toContain("10 queued · 3 running · 2 blocked");
 expect(section.textContent).toContain("6 landed in 24h");

 const velGroup = within(section).getByRole("group", { name: "Landed velocity window" });
 fireEvent.click(within(velGroup).getByRole("button", { name: "6h" }));
 expect(section.textContent).toContain("3 landed in 6h");
 expect(section.textContent).toContain("1 fix");

 fireEvent.click(within(velGroup).getByRole("button", { name: "2h" }));
 expect(section.textContent).toContain("1 landed in 2h");

 // Clicking M1 in Top-25 Queue Front filters the queue table to M1.
 const frontPanel = within(section).getByLabelText("Top-25 Queue Front by Milestone");
 fireEvent.click(within(frontPanel).getByRole("button", { name: /M1/ }));
 expect(Array.from(container.querySelectorAll("tbody tr")).map(r => r.getAttribute("data-row-id"))).toEqual(["m1-a"]);
});

test("Milestone Burn-Down Strip takes 24h landed counts from landed velocity, including landing-only milestones", () => {
 route("/queue");
 const now = Date.now();
 const snap = {
  ...snapshotData,
  items: [
   { ...snapshotData.items[0], item_id: "i1", title: "Build M1 feature", category: "feature", roadmap_milestone: "M1", place: 1, updated_at_ms: now, projected_state: { state: "running", raw_state: "in-queue" } },
  ],
 };
 const landedVelocity = {
  "24h": { window: "24h", total_landed: 3, partial: false, sample_size: 3, by_milestone: [
   { milestone: "M1", count: 2, features: 2, fixes: 0, docs: 0, maintenance: 0 },
   { milestone: "M2", count: 1, features: 0, fixes: 1, docs: 0, maintenance: 0 },
  ] },
 };
 render(<ItemsView waiting={[{ ...rows[0], item_id: "i1", place: 1, class: "moving", human_phrase: "Running in lane" }]} snapshot={snap} landedVelocity={landedVelocity} />);
 const strip = screen.getByRole("region", { name: "Milestone Burn-Down" });
 const names = Array.from(strip.querySelectorAll(".queue-milestone__name")).map(el => el.textContent);
 expect(names).toEqual(["M1", "M2"]);
 expect(strip.textContent).toContain("2 landed (24h)");
 expect(strip.textContent).toContain("1 landed (24h)");
});

test("Owner-Blocked tab and skip reasons accept planner question_holds", () => {
 route("/queue?tab=owner-blocked");
 const questionRow = { ...rows[0], item_id: "item-q", class: "ready", why: "held", question_holds: [{ ref: "OQ-9", title: "Design question" }] } as unknown as WaitingRow;
 render(<ItemsView waiting={[questionRow]} snapshot={snapshotData} />);
 expect(screen.getByText(/Waiting on open question in Design question/)).toBeTruthy();
});

test("Recently Landed renders from the landings feed when the snapshot holds only active items", () => {
 route("/queue?tab=landed");
 const now = Date.now();
 const snap = { ...snapshotData, items: [{ ...snapshotData.items[0], item_id: "i1", title: "Active work", roadmap_milestone: "M1", place: 1, projected_state: { state: "running", raw_state: "in-queue" } }] };
 const landings = [
  { kind: "landing", item_id: "old-m1", item_title: "Older M1 landing", category: "doc", roadmap_milestone: "M1", result: "landed", at_ms: now - 5000, event_seq: 1, epistemic_state: "recorded" },
  { kind: "landing", item_id: "new-m2", item_title: "Newest M2 landing", category: "fix", roadmap_milestone: "M2", result: "landed", at_ms: now, event_seq: 2, epistemic_state: "recorded" },
  { kind: "landing", item_id: "refused-x", item_title: "Refused", category: "fix", roadmap_milestone: "M2", result: "refused", at_ms: now, event_seq: 3, epistemic_state: "recorded" },
 ] as LandingRow[];
 const { unmount } = render(<ItemsView waiting={[]} snapshot={snap} landings={landings} />);
 const ids = Array.from(document.querySelectorAll("tr[data-row-id]")).map(el => el.getAttribute("data-row-id"));
 expect(ids).toEqual(["new-m2", "old-m1"]);
 expect(screen.getByText("Newest M2 landing")).toBeTruthy();
 unmount();
 route("/queue?tab=landed&milestone=M1");
 render(<ItemsView waiting={[]} snapshot={snap} landings={landings} />);
 expect(Array.from(document.querySelectorAll("tr[data-row-id]")).map(el => el.getAttribute("data-row-id"))).toEqual(["old-m1"]);
});

test("Milestone Burn-Down keeps operational buckets with 24h landings even when no active item sits in them", () => {
 route("/queue");
 const now = Date.now();
 const snap = {
  ...snapshotData,
  items: [
   { ...snapshotData.items[0], item_id: "i1", title: "Build M1 feature", category: "feature", roadmap_milestone: "M1", place: 1, updated_at_ms: now, projected_state: { state: "running", raw_state: "in-queue" } },
  ],
 };
 const landedVelocity = {
  "24h": { window: "24h", total_landed: 3, partial: false, sample_size: 3, by_milestone: [
   { milestone: "M1", count: 0, features: 0, fixes: 0, docs: 0, maintenance: 0 },
   { milestone: "Fixers", count: 2, features: 0, fixes: 2, docs: 0, maintenance: 0 },
   { milestone: "Unmilestoned", count: 1, features: 0, fixes: 0, docs: 1, maintenance: 0 },
  ] },
 };
 render(<ItemsView waiting={[{ ...rows[0], item_id: "i1", place: 1, class: "moving", human_phrase: "Running in lane" }]} snapshot={snap} landedVelocity={landedVelocity} />);
 const strip = screen.getByRole("region", { name: "Milestone Burn-Down" });
 const names = Array.from(strip.querySelectorAll(".queue-milestone__name")).map(el => el.textContent);
 expect(names).toEqual(["M1", "Fixers", "Unmilestoned"]);
 expect(strip.textContent).toContain("2 landed (24h)");
 expect(strip.textContent).toContain("1 landed (24h)");
});

test("Recently Landed rows show the muted secondary ID beside a plain-English landings title", () => {
 route("/queue?tab=landed");
 const now = Date.now();
 const snap = { ...snapshotData, items: [{ ...snapshotData.items[0], item_id: "i1", title: "Active work", roadmap_milestone: "M1", place: 1, projected_state: { state: "running", raw_state: "in-queue" } }] };
 const landings = [
  { kind: "landing", item_id: "titled-a", item_title: "Plain title landing", category: "fix", roadmap_milestone: "M1", result: "landed", at_ms: now, event_seq: 1, epistemic_state: "recorded" },
  { kind: "landing", item_id: "untitled-b", category: "fix", roadmap_milestone: "M1", result: "landed", at_ms: now - 1000, event_seq: 2, epistemic_state: "recorded" },
 ] as LandingRow[];
 render(<ItemsView waiting={[]} snapshot={snap} landings={landings} />);
 const titled = document.querySelector('tr[data-row-id="titled-a"]') as HTMLElement;
 const muted = titled.querySelector(".queue-item__id.muted");
 expect(muted?.querySelector("code")?.textContent).toBe("titled-a");
 const untitled = document.querySelector('tr[data-row-id="untitled-b"]') as HTMLElement;
 expect(untitled.querySelectorAll("code").length === 0 || Array.from(untitled.querySelectorAll("code")).every(el => el.textContent !== "untitled-b")).toBe(true);
});
