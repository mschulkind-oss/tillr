import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { TraceCostPage } from "../src/components/TraceCostPage";
import { TraceExecutionDag } from "../src/components/TraceExecutionDag";
import { TraceTimeBreakdown } from "../src/components/TraceTimeBreakdown";
import { TraceSplitBanner } from "../src/components/TraceSplitBanner";
import { TraceSpendBreakdown } from "../src/components/TraceSpendBreakdown";
import type {
  TraceItemDetailData,
  TraceSplitInfo,
  TraceItemsData,
  TraceRunDetailData,
} from "../src/models/traceTypes";
import { envelope } from "./fixtures";

// Minimal ResizeObserver polyfill for ReactFlow & Recharts in jsdom.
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

const sampleItems: TraceItemsData = {
  total_count: 2,
  items: [
    {
      item_id: "item-expensive",
      title: "Expensive neon build",
      state: "working",
      run_count: 2,
      turns: 4,
      wall_ms: 45000,
      input_tokens: 500000,
      output_tokens: 80000,
      cache_read: 1500000,
      cache_write: 0,
      total_tokens: 2080000,
      cache_hit_rate: 75,
      est_cost_usd: 12.45,
      expensive_cost_usd: 12.15,
      expensive_cost_share: 97.6,
      models: [
        {
          model: "gemini-4-neon",
          expensive: true,
          input_tokens: 450000,
          output_tokens: 75000,
          cache_read: 1400000,
          cache_write: 0,
          total_tokens: 1925000,
          est_cost_usd: 12.15,
          cost_share: 97.6,
          turns: 3,
          runs: 1,
        },
      ],
      last_run_at_ms: 20000,
      updated_at_ms: 20000,
      is_split_parent: true,
      is_split_child: false,
      split_child_count: 1,
      blocked_by_count: 1,
      blocks_count: 0,
    },
    {
      item_id: "item-cheap",
      title: "Cheap flash build",
      state: "landed",
      run_count: 1,
      turns: 2,
      wall_ms: 12000,
      input_tokens: 100000,
      output_tokens: 10000,
      cache_read: 300000,
      cache_write: 0,
      total_tokens: 410000,
      cache_hit_rate: 75,
      est_cost_usd: 0.04,
      expensive_cost_usd: 0,
      expensive_cost_share: 0,
      models: [],
      last_run_at_ms: 10000,
      updated_at_ms: 10000,
      is_split_parent: false,
      is_split_child: false,
      split_child_count: 0,
      blocked_by_count: 0,
      blocks_count: 0,
    },
  ],
};

const sampleDetail: TraceItemDetailData = {
  item: sampleItems.items[0],
  split_info: {
    is_parent: true,
    is_child: false,
    children: [
      { item_id: "item-part-a", title: "Part A", state: "queued", label: "part-a" },
    ],
    blocked_by: [
      { item_id: "item-cheap", title: "Cheap flash build", state: "landed", kind: "blocked_by" },
    ],
    blocks: [],
    note: "Multi-item split-graph view is not yet built in v1; click any linked item to inspect its trace and cost individually.",
  },
  model_summary: [
    {
      model: "gemini-4-neon",
      expensive: true,
      runs: 1,
      turns: 3,
      wall_ms: 35000,
      total_tokens: 1925000,
      est_cost_usd: 12.15,
      price_pct: 97.6,
      tokens_pct: 92.5,
      work_pct: 77.8,
    },
    {
      model: "claude-haiku-5.5",
      expensive: false,
      runs: 1,
      turns: 1,
      wall_ms: 10000,
      total_tokens: 155000,
      est_cost_usd: 0.3,
      price_pct: 2.4,
      tokens_pct: 7.5,
      work_pct: 22.2,
    },
  ],
  seat_summary: [
    { seat: "judge", runs: 1, turns: 3, wall_ms: 35000, total_tokens: 1925000, est_cost_usd: 12.15, cost_share: 97.6 },
    { seat: "build", runs: 1, turns: 1, wall_ms: 10000, total_tokens: 155000, est_cost_usd: 0.30, cost_share: 2.4 },
  ],
  seat_model_summary: [
    {
      seat: "judge",
      model: "gemini-4-neon",
      expensive: true,
      runs: 1,
      turns: 3,
      wall_ms: 35000,
      total_tokens: 1925000,
      est_cost_usd: 12.15,
      price_pct: 97.6,
      tokens_pct: 92.5,
      work_pct: 77.8,
    },
    {
      seat: "build",
      model: "claude-haiku-5.5",
      expensive: false,
      runs: 1,
      turns: 1,
      wall_ms: 10000,
      total_tokens: 155000,
      est_cost_usd: 0.3,
      price_pct: 2.4,
      tokens_pct: 7.5,
      work_pct: 22.2,
    },
  ],
  dag: {
    nodes: [
      {
        id: "run-build-1",
        run_id: "run-build-1",
        attempt: 1,
        stage: "work",
        kind: "agent",
        seat: "build",
        backend: "pi",
        model: "claude-haiku-5.5",
        expensive: false,
        status: "exited",
        started_at_ms: 1000,
        finished_at_ms: 11000,
        wall_ms: 10000,
        turns: 1,
        input_tokens: 50000,
        output_tokens: 5000,
        cache_read: 100000,
        cache_write: 0,
        total_tokens: 155000,
        est_cost_usd: 0.30,
        cost_share: 2.4,
        models: [],
        log_present: true,
      },
      {
        id: "run-judge-1",
        run_id: "run-judge-1",
        attempt: 1,
        stage: "judge",
        kind: "agent",
        seat: "judge",
        backend: "pi",
        model: "gemini-4-neon",
        expensive: true,
        status: "exited",
        started_at_ms: 12000,
        finished_at_ms: 47000,
        wall_ms: 35000,
        turns: 3,
        input_tokens: 450000,
        output_tokens: 75000,
        cache_read: 1400000,
        cache_write: 0,
        total_tokens: 1925000,
        est_cost_usd: 12.15,
        cost_share: 97.6,
        models: [],
        log_present: true,
      },
    ],
    edges: [{ id: "e-1", source: "run-build-1", target: "run-judge-1", kind: "stage" }],
  },
};

const sampleRun: TraceRunDetailData = {
  run_id: "run-judge-1",
  item_id: "item-expensive",
  stage: "judge",
  seat: "judge",
  backend: "pi",
  model: "gemini-4-neon",
  expensive: true,
  status: "exited",
  started_at_ms: 12000,
  finished_at_ms: 47000,
  log_status: "present",
  time_breakdown: {
    total_wall_ms: 35000,
    model_think_ms: 25000,
    tool_wait_ms: 8000,
    overhead_ms: 2000,
  },
  spans: [
    {
      id: "turn-1",
      turn_index: 1,
      kind: "llm_turn",
      name: "Turn 1",
      label: "Turn 1 · gemini-4-neon",
      model: "gemini-4-neon",
      expensive: true,
      started_at_ms: 12000,
      finished_at_ms: 22000,
      duration_ms: 10000,
      offset_ms: 0,
      is_slowest: true,
      est_cost_usd: 4.5,
      input_tokens: 150000,
      output_tokens: 25000,
      cache_read: 400000,
    },
    {
      id: "tool-tc-1",
      parent_id: "turn-1",
      turn_index: 1,
      kind: "tool_call",
      name: "read",
      label: "read: tools/tillr-view/serve.go",
      started_at_ms: 22000,
      finished_at_ms: 30000,
      duration_ms: 8000,
      offset_ms: 10000,
      is_slowest: true,
      args_preview: '{"path":"tools/tillr-view/serve.go"}',
    },
  ],
  context_reads: [
    {
      path: "tools/tillr-view/serve.go",
      read_count: 3,
      lines_read: 600,
      bytes_read: 24576,
      file_size_bytes: 12288,
      pct_of_file: 200,
      file_exists: true,
      tools: ["read"],
      turn_indices: [1, 2],
    },
  ],
  series: [
    {
      turn_index: 1,
      model: "gemini-4-neon",
      expensive: true,
      cache_read: 400000,
      fresh_input: 150000,
      output: 25000,
      cache_write: 0,
      total_tokens: 575000,
      turn_cost_usd: 4.5,
      cumulative_cost_usd: 4.5,
      duration_ms: 10000,
    },
  ],
  turns: [
    {
      turn_index: 1,
      model: "gemini-4-neon",
      expensive: true,
      started_at_ms: 12000,
      finished_at_ms: 22000,
      duration_ms: 10000,
      est_cost_usd: 4.5,
      input_tokens: 150000,
      output_tokens: 25000,
      cache_read: 400000,
      cache_write: 0,
      thinking: "checking serve.go routes",
      text: "Inspecting serve.go now.",
      tool_calls: [
        {
          id: "tc-1",
          name: "read",
          arguments: '{"path":"tools/tillr-view/serve.go"}',
          result: "package main\n// serve.go body",
          result_bytes: 29,
          duration_ms: 8000,
        },
      ],
    },
  ],
};

test("TraceCostPage renders spend strip, split banner, waterfall, context manifest, and transcript", async () => {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/api/v1/trace/items") {
      return new Response(JSON.stringify(envelope(sampleItems)));
    }
    if (url.pathname === "/api/v1/trace/items/item-expensive") {
      return new Response(JSON.stringify(envelope(sampleDetail)));
    }
    if (url.pathname === "/api/v1/trace/runs/run-judge-1") {
      return new Response(JSON.stringify(envelope(sampleRun)));
    }
    throw new Error(`Unexpected fetch: ${url.pathname}`);
  });
  vi.stubGlobal("fetch", fetchMock);

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <TraceCostPage live={false} paused={false} />
    </QueryClientProvider>,
  );

  // Spend strip & split banner
  await screen.findByRole("heading", { name: "Expensive neon build", level: 1 });
  expect(screen.getByText(/Multi-item split-graph view is not yet built in v1/)).toBeTruthy();
  expect(screen.getByRole("link", { name: /item-part-a/ })).toBeTruthy();

  // Waterfall, context manifest, and transcript
  // The inline node inspector and the waterfall both name the serve.go read.
  await screen.findAllByText("tools/tillr-view/serve.go");
  expect(screen.getByText("3x")).toBeTruthy();
  expect(screen.getByText("200%")).toBeTruthy();
  expect(screen.getByText("Inspecting serve.go now.")).toBeTruthy();

  // Clicking a waterfall bar focuses its tool call in transcript
  fireEvent.click(screen.getByRole("button", { name: /read: tools\/tillr-view\/serve\.go/ }));
  expect(screen.getByText(/serve\.go body/)).toBeTruthy();
});

test("TraceCostPage collapses the item picker once an item is selected and toggles it back", async () => {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://localhost");
    if (url.pathname === "/api/v1/trace/items") return new Response(JSON.stringify(envelope(sampleItems)));
    if (url.pathname === "/api/v1/trace/items/item-expensive") return new Response(JSON.stringify(envelope(sampleDetail)));
    if (url.pathname === "/api/v1/trace/runs/run-judge-1") return new Response(JSON.stringify(envelope(sampleRun)));
    throw new Error(`Unexpected fetch: ${url.pathname}`);
  }));

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <TraceCostPage itemId="item-expensive" live={false} paused={false} />
    </QueryClientProvider>,
  );

  await screen.findByRole("heading", { name: "Expensive neon build", level: 1 });
  const toggle = screen.getByRole("button", { name: "Items" });
  expect(toggle.getAttribute("aria-expanded")).toBe("false");
  expect(screen.queryByRole("complementary", { name: /Items sorted/ })).toBeNull();

  fireEvent.click(toggle);
  expect(toggle.getAttribute("aria-expanded")).toBe("true");
  expect(screen.getByRole("complementary", { name: /Items sorted/ })).toBeTruthy();
});

test("TraceTimeBreakdown shows the run header, three-way summary, and top six tools with show-all", () => {
  const tools = Array.from({ length: 8 }, (_, i) => ({
    id: `tool-${i}`,
    turn_index: 1,
    kind: "tool_call" as const,
    name: `tool-${i}`,
    label: `tool-${i}`,
    started_at_ms: 0,
    finished_at_ms: (i + 1) * 1000,
    duration_ms: (i + 1) * 1000,
    offset_ms: 0,
  }));
  render(
    <TraceTimeBreakdown
      run={sampleRun}
      timeBreakdown={sampleRun.time_breakdown}
      spans={tools}
    />,
  );

  expect(screen.getByText("Tool exec")).toBeTruthy();
  expect(screen.getByText("Model think")).toBeTruthy();
  expect(screen.getByText("Overhead")).toBeTruthy();
  const rows = () => document.querySelectorAll(".trace-top-tools__row");
  expect(rows().length).toBe(6);
  expect(rows()[0].textContent).toContain("tool-7");

  fireEvent.click(screen.getByRole("button", { name: "Show all 8" }));
  expect(rows().length).toBe(8);
});

const emptySplitInfo: TraceSplitInfo = {
  is_parent: false,
  is_child: false,
  children: [],
  blocked_by: [],
  blocks: [],
};

test("TraceSplitBanner shows a neutral Dependencies strip without the split caveat for dependencies-only items", () => {
  const onSelectItem = vi.fn();
  const { container } = render(
    <TraceSplitBanner
      splitInfo={{
        ...emptySplitInfo,
        blocked_by: [{ item_id: "item-cheap", title: "Cheap flash build", state: "landed" }],
        blocks: [{ item_id: "item-after", title: "After build", state: "queued" }],
      }}
      onSelectItem={onSelectItem}
    />,
  );

  expect(screen.getByText("Dependencies")).toBeTruthy();
  expect(screen.queryByText("Split Item")).toBeNull();
  expect(screen.queryByText(/Multi-item split-graph view is not yet built/)).toBeNull();
  expect(screen.getByText("Blocked by:")).toBeTruthy();
  expect(screen.getByText("Blocks:")).toBeTruthy();
  expect(container.querySelector('.trace-split[data-kind="dependencies"]')).toBeTruthy();
  expect(container.querySelector('.trace-split[data-kind="split"]')).toBeNull();

  fireEvent.click(screen.getByRole("link", { name: /item-cheap/ }));
  expect(onSelectItem).toHaveBeenCalledWith("item-cheap");
});

test("TraceSplitBanner shows the amber Split Item callout with the v1 note for split parents and children", () => {
  const { container } = render(
    <TraceSplitBanner
      splitInfo={{
        ...emptySplitInfo,
        is_parent: true,
        children: [{ item_id: "item-part-a", title: "Part A", state: "queued" }],
        blocked_by: [{ item_id: "item-cheap", title: "Cheap flash build", state: "landed" }],
      }}
      onSelectItem={vi.fn()}
    />,
  );

  expect(screen.getByText("Split Item")).toBeTruthy();
  expect(
    screen.getByText(/Multi-item split-graph view is not yet built in v1; click any linked child\/parent item/),
  ).toBeTruthy();
  expect(screen.getByText("Split children (1):")).toBeTruthy();
  expect(screen.getByRole("link", { name: /item-part-a/ })).toBeTruthy();
  expect(screen.getByText("Blocked by:")).toBeTruthy();
  expect(container.querySelector('.trace-split[data-kind="split"]')).toBeTruthy();
  expect(screen.queryByText("Dependencies")).toBeNull();
});

test("TraceSplitBanner renders nothing for items with no split or dependency links", () => {
  const { container } = render(<TraceSplitBanner splitInfo={emptySplitInfo} onSelectItem={vi.fn()} />);
  expect(container.innerHTML).toBe("");
});

test("TraceExecutionDag provides toolbar controls, expensive-only toggle, fullscreen modal with inspector, and Escape close", () => {
  const onSelectRun = vi.fn();
  const onJumpToDrilldown = vi.fn();

  render(
    <TraceExecutionDag
      dag={sampleDetail.dag}
      itemTotalTokens={sampleItems.items[0].total_tokens}
      spendHighlight={null}
      selectedRunId="run-judge-1"
      onSelectRun={onSelectRun}
      runDetail={sampleRun}
      onJumpToDrilldown={onJumpToDrilldown}
    />,
  );

  expect(screen.getByRole("button", { name: "Focus selected" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Fit all" })).toBeTruthy();
  const expensiveBtn = screen.getByRole("button", { name: "Expensive only" });
  expect(expensiveBtn.getAttribute("aria-pressed")).toBe("false");

  fireEvent.click(expensiveBtn);
  expect(expensiveBtn.getAttribute("aria-pressed")).toBe("true");

  // Open fullscreen modal
  fireEvent.click(screen.getByRole("button", { name: /Expand/ }));
  const dialog = screen.getByRole("dialog", { name: "Execution DAG" });
  expect(dialog).toBeTruthy();

  // Inspector drawer shows selected node timing, cost, top context reads, and jump button
  expect(screen.getByText("Node inspector")).toBeTruthy();
  expect(screen.getByText("Model think")).toBeTruthy();
  expect(screen.getByText("25.0s (71%)")).toBeTruthy();
  expect(screen.getByText("tools/tillr-view/serve.go")).toBeTruthy();

  // Collapse and reopen inspector drawer
  fireEvent.click(screen.getByRole("button", { name: "Collapse node inspector" }));
  expect(screen.queryByText("Node inspector")).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Inspector" }));
  expect(screen.getByText("Node inspector")).toBeTruthy();

  // Press Escape to close modal
  fireEvent.keyDown(window, { key: "Escape" });
  expect(screen.queryByRole("dialog")).toBeNull();

  // Reopen and jump to drill-down
  fireEvent.click(screen.getByRole("button", { name: /Expand/ }));
  fireEvent.click(screen.getByRole("button", { name: /Jump to full drill-down/ }));
  expect(screen.queryByRole("dialog")).toBeNull();
});

test("TraceExecutionDag shows the node inspector inline and jumps to turns and tools", () => {
  const onJumpToDrilldown = vi.fn();
  render(
    <TraceExecutionDag
      dag={sampleDetail.dag}
      itemTotalTokens={sampleItems.items[0].total_tokens}
      spendHighlight={null}
      selectedRunId="run-judge-1"
      onSelectRun={vi.fn()}
      runDetail={sampleRun}
      onJumpToDrilldown={onJumpToDrilldown}
    />,
  );

  expect(screen.getByText("Node inspector")).toBeTruthy();
  expect(screen.getByText("Model think")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Inspect turns & tools ↓" }));
  expect(onJumpToDrilldown).toHaveBeenCalledTimes(1);
});

test("TraceSpendBreakdown sorts by price, switches to seat × model, and toggles a dismissable highlight", () => {
  const onHighlight = vi.fn();
  const { rerender } = render(
    <TraceSpendBreakdown
      modelRows={sampleDetail.model_summary}
      seatModelRows={sampleDetail.seat_model_summary}
      highlight={null}
      onHighlight={onHighlight}
    />,
  );

  const rows = Array.from(document.querySelectorAll<HTMLButtonElement>(".trace-spend-row"));
  expect(rows[0].textContent).toContain("gemini-4-neon");
  expect(rows[1].textContent).toContain("claude-haiku-5.5");
  expect(screen.getByRole("columnheader", { name: "% Price" })).toBeTruthy();
  expect(screen.getByRole("columnheader", { name: "% Tokens" })).toBeTruthy();
  expect(screen.getByRole("columnheader", { name: "% Work" })).toBeTruthy();

  fireEvent.click(screen.getByRole("button", { name: /claude-haiku-5\.5/ }));
  expect(onHighlight).toHaveBeenLastCalledWith({ seat: null, model: "claude-haiku-5.5" });

  fireEvent.click(screen.getByRole("button", { name: "By Seat × Model" }));
  fireEvent.click(screen.getByRole("button", { name: /build · claude-haiku-5\.5/ }));
  expect(onHighlight).toHaveBeenLastCalledWith({ seat: "build", model: "claude-haiku-5.5" });

  rerender(
    <TraceSpendBreakdown
      modelRows={sampleDetail.model_summary}
      seatModelRows={sampleDetail.seat_model_summary}
      highlight={{ seat: "build", model: "claude-haiku-5.5" }}
      onHighlight={onHighlight}
    />,
  );
  expect(screen.getByText("Highlighting build × claude-haiku-5.5")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Clear DAG highlight" }));
  expect(onHighlight).toHaveBeenLastCalledWith(null);
});

test("TraceExecutionDag weights nodes by cost share and dims nodes outside a spend highlight", () => {
  const { container } = render(
    <TraceExecutionDag
      dag={sampleDetail.dag}
      itemTotalTokens={sampleItems.items[0].total_tokens}
      spendHighlight={{ seat: null, model: "gemini-4-neon" }}
      selectedRunId="run-judge-1"
      onSelectRun={vi.fn()}
      runDetail={sampleRun}
    />,
  );

  const judge = container.querySelector('.trace-dag-node[data-highlighted="true"]');
  expect(judge?.getAttribute("data-weight")).toBe("heavy");
  const build = container.querySelector('.trace-dag-node[data-dimmed="true"]');
  expect(build?.textContent).toContain("build");
  expect(build?.getAttribute("data-weight")).toBe("quiet");
});

test("TraceExecutionDag inspector shows the run profile with top tools and repeat-run context", () => {
  render(
    <TraceExecutionDag
      dag={sampleDetail.dag}
      itemTotalTokens={sampleItems.items[0].total_tokens}
      spendHighlight={null}
      selectedRunId="run-judge-1"
      onSelectRun={vi.fn()}
      runDetail={sampleRun}
    />,
  );

  const profile = screen.getByRole("region", { name: "Run profile" });
  expect(profile.textContent).toContain("Item token share");
  const tools = document.querySelector(".trace-run-profile__tool-list");
  expect(tools?.textContent).toContain("read");
  expect(screen.getByText(/of 1 attempt for judge/)).toBeTruthy();
});
