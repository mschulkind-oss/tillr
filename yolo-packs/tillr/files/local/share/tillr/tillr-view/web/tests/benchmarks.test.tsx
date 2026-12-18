// The /benchmarks explorer: run selector and provenance, the Pareto chart, the matrix filter
// and the drill-down. Every figure absent from the fixture must read `unrecorded`, never zero.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { BenchmarksPage } from "../src/components/BenchmarksPage";
import { envelope } from "./fixtures";
import type { BenchCellBody, BenchListBody, BenchRunBody } from "../src/models/benchmarks";

class MockResizeObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
}

beforeEach(() => {
  vi.stubGlobal("ResizeObserver", MockResizeObserver);
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

const meta = { run_id: "run-a", source_dir: "/d/run-a", created_at: "2026-12-01T00:00:00Z", seat: "build", node: "n1", dry_run: false, case_count: 4, candidate_count: 2, epistemic_state: "observed" };

const run: BenchRunBody = {
  meta,
  provenance: {
    ground_truth: { epistemic_state: "observed" },
    track2: { epistemic_state: "unrecorded" },
    calibration: { epistemic_state: "unrecorded" },
  },
  candidates: [
    { index: 0, label: "alpha", model: "m-a" },
    { index: 1, label: "beta", model: "m-b" },
  ],
  leaderboard: [
    { index: 0, label: "alpha", cases: 4, valid: 2, agree: 1, false_pass: 0, false_reject: 1, timeouts: 0, no_footer: 1, blocked: 1, errors: 0, pass_rate: 0.5, real_defect_recall: 1, false_alarm_rate: 0, median_wall_ms: 1200, avg_wall_ms: 1300, tokens: { input: 10, cache_read: 0, cache_write: 0, output: 5, reasoning: 0, total: 5000 } },
    { index: 1, label: "beta", cases: 4, valid: 2, agree: 1, false_pass: 0, false_reject: 0, timeouts: 1, no_footer: 0, blocked: 0, errors: 1, pass_rate: 1, real_defect_recall: 1, false_alarm_rate: 0.5, median_wall_ms: 3000, avg_wall_ms: 3100, tokens: { input: 10, cache_read: 0, cache_write: 0, output: 5, reasoning: 0, total: 9000 } },
  ],
  cases: [
    { case_index: 0, run_id: "run-a", item_id: "item-1", baseline_verdict: "PASS", baseline_model: "m-a", ground_truth_class: "real_defect", disagreement: true, cells: [
      { candidate_index: 0, label: "alpha", status: "ok", verdict: "PASS" },
      { candidate_index: 1, label: "beta", status: "ok", verdict: "FAIL" },
    ] },
    { case_index: 1, run_id: "run-a", item_id: "item-2", baseline_verdict: "FAIL", baseline_model: "m-a", ground_truth_class: "clean", disagreement: true, cells: [
      { candidate_index: 0, label: "alpha", status: "ok", verdict: "FAIL" },
      { candidate_index: 1, label: "beta", status: "timeout", verdict: "" },
    ] },
    { case_index: 2, run_id: "run-a", item_id: "item-3", baseline_verdict: "PASS", baseline_model: "m-a", ground_truth_class: "real_defect", disagreement: false, cells: [
      { candidate_index: 0, label: "alpha", status: "blocked", verdict: "" },
      { candidate_index: 1, label: "beta", status: "error", verdict: "" },
    ] },
    { case_index: 3, run_id: "run-a", item_id: "item-4", baseline_verdict: "", baseline_model: "m-a", ground_truth_class: "clean", disagreement: true, cells: [
      { candidate_index: 0, label: "alpha", status: "no-footer", verdict: "" },
      { candidate_index: 1, label: "beta", status: "ok", verdict: "PASS" },
    ] },
  ],
};

const cell: BenchCellBody = {
  run_id: "run-a",
  case: run.cases[0],
  candidate: { index: 0, label: "alpha" },
  status: "ok",
  verdict: "PASS",
  committed: true,
  wall_ms: 1200,
  tokens: 5000,
  telemetry: { accounting_provider: "p", accounting_status: "recorded", input_tokens: 10, cache_read_tokens: null, cache_write_tokens: 3, output_tokens: 5, reasoning_tokens: null },
  diff: { text: "+added line", truncated: true, epistemic_state: "observed" },
  reasoning: { text: "the change is correct", truncated: false, epistemic_state: "observed" },
  check_outputs: [{ command: "go test ./...", exit_code: 0, is_error: false, output: "ok pkg" }],
  track2: { epistemic_state: "unrecorded" },
  calibration: { epistemic_state: "unrecorded" },
};

const list: BenchListBody = {
  searched_dirs: ["/d"],
  runs: [meta, { ...meta, run_id: "run-b", created_at: "2026-12-02T00:00:00Z" }],
};

function renderPage(route: string, runId?: string) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/api/v1/benchmarks") return new Response(JSON.stringify(envelope(list)));
    if (url.pathname === "/api/v1/benchmarks/run-a") return new Response(JSON.stringify(envelope(run)));
    if (url.pathname === "/api/v1/benchmarks/run-a/cells/0/0") return new Response(JSON.stringify(envelope(cell)));
    return new Response(JSON.stringify({ error: { code: "unknown-route", message: "no" } }), { status: 404 });
  });
  vi.stubGlobal("fetch", fetchMock);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <BenchmarksPage runId={runId} route={route} />
    </QueryClientProvider>,
  );
  return fetchMock;
}

test("the selector lists discovered runs and the page shows provenance badges", async () => {
  renderPage("/benchmarks/run-a", "run-a");
  const select = (await screen.findByRole("combobox", { name: "Benchmark run" })) as HTMLSelectElement;
  await waitFor(() => expect(select.value).toBe("run-a"));
  expect(within(select).getAllByRole("option").map(o => (o as HTMLOptionElement).value)).toEqual(["", "run-a", "run-b"]);
  const provenance = document.querySelector(".bench-provenance-row") as HTMLElement;
  expect(within(provenance).getByText("Ground truth: OBSERVED")).toBeTruthy();
  expect(within(provenance).getByText("Track 2: UNRECORDED")).toBeTruthy();
  expect(within(provenance).getByText("Calibration: UNRECORDED")).toBeTruthy();
});

test("the leaderboard keeps no-footer, timeout and blocked as separate badges", async () => {
  renderPage("/benchmarks/run-a", "run-a");
  const board = await screen.findByRole("table", { name: "Leaderboard" });
  expect(within(board).getByText("∅ no-footer 1")).toBeTruthy();
  expect(within(board).getByText("⏱ timeout 1")).toBeTruthy();
  expect(within(board).getByText("⊘ blocked 1")).toBeTruthy();
  expect(within(board).getByText("⚠ errors 1")).toBeTruthy();
});

test("the Pareto chart marks the frontier and shows no dollar axis", async () => {
  renderPage("/benchmarks/run-a", "run-a");
  const legend = await screen.findByRole("list", { name: "Pareto legend" });
  // alpha is faster and uses fewer tokens at 0.5; beta reaches 1.0 at higher latency: both are on the frontier.
  expect(within(legend).getByText(/Frontier \(★\): alpha, beta/)).toBeTruthy();
  expect(screen.getByRole("img", { name: /Pass rate against median latency/ })).toBeTruthy();
  expect(document.body.textContent).not.toMatch(/USD|\$\d|cost/i);
});

test("the matrix encodes every status and the disagreements filter hides agreeing rows", async () => {
  renderPage("/benchmarks/run-a", "run-a");
  const matrix = await screen.findByRole("table", { name: "Case by model matrix" });
  for (const word of ["PASS", "FAIL", "BLOCKED", "TIMEOUT", "NO-FOOTER", "ERROR"]) {
    expect(within(matrix).getAllByText(word, { exact: false }).length).toBeGreaterThan(0);
  }
  expect(within(matrix).getByRole("button", { name: "case 2, alpha: BLOCKED" })).toBeTruthy();
  expect(within(matrix).getByText("item-3")).toBeTruthy();
  fireEvent.click(screen.getByRole("checkbox", { name: /Disagreements only/ }));
  expect(within(matrix).queryByText("item-3")).toBeNull();
  expect(within(matrix).getByText("item-4")).toBeTruthy();
});

test("a cell opens the side-by-side drill-down with explicit unrecorded badges", async () => {
  renderPage("/benchmarks/run-a?case=0&candidate=0", "run-a");
  const drill = await screen.findByRole("complementary", { name: "Cell drill-down" });
  await within(drill).findByText("+added line");
  expect(within(drill).getByText("the change is correct")).toBeTruthy();
  expect(within(drill).getByText("go test ./...", { exact: false })).toBeTruthy();
  expect(within(drill).getByText("truncated")).toBeTruthy();
  const track2 = drill.querySelector('[data-sidecar="track2"]') as HTMLElement;
  expect(within(track2).getByText("UNRECORDED")).toBeTruthy();
  const tokens = within(drill).getByRole("table", { name: "Token breakdown by kind" });
  expect(within(tokens).getAllByText("UNRECORDED").length).toBe(2);
  expect(within(tokens).getByText("5,000")).toBeTruthy();
});

test("a cell click navigates to the drill-down URL", async () => {
  renderPage("/benchmarks/run-a", "run-a");
  const button = await screen.findByRole("button", { name: "case 0, alpha: PASS" });
  fireEvent.click(button);
  expect(window.location.search).toBe("?case=0&candidate=0");
});

test("missing telemetry, check outputs and a Track 2 row each show an UNRECORDED badge", async () => {
  const sparse: BenchCellBody = {
    ...cell,
    telemetry: undefined,
    check_outputs: [],
    track2: { epistemic_state: "recorded", note: "no Track 2 row for this cell" },
    calibration: { epistemic_state: "unrecorded" },
  };
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/api/v1/benchmarks") return new Response(JSON.stringify(envelope(list)));
    if (url.pathname === "/api/v1/benchmarks/run-a") return new Response(JSON.stringify(envelope(run)));
    if (url.pathname === "/api/v1/benchmarks/run-a/cells/0/0") return new Response(JSON.stringify(envelope(sparse)));
    return new Response("{}", { status: 404 });
  }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <BenchmarksPage runId="run-a" route="/benchmarks/run-a?case=0&candidate=0" />
    </QueryClientProvider>,
  );
  const drill = await screen.findByRole("complementary", { name: "Cell drill-down" });
  await within(drill).findByText("+added line");
  const tokens = within(drill).getByRole("table", { name: "Token breakdown by kind" });
  expect(within(tokens).getAllByText("UNRECORDED").length).toBe(5);
  expect(within(drill).getByText("no check outputs recorded for this cell").previousElementSibling?.textContent).toBe("UNRECORDED");
  const track2 = drill.querySelector('[data-sidecar="track2"]') as HTMLElement;
  expect(within(track2).getByText("UNRECORDED")).toBeTruthy();
  expect(within(track2).getByText("no Track 2 row for this cell")).toBeTruthy();
});
