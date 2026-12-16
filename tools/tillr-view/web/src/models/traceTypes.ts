export type TraceSortKey = "cost" | "slowest" | "recent";

export interface TraceModelBreakdown {
  model: string;
  expensive: boolean;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
  total_tokens: number;
  est_cost_usd: number;
  cost_share: number;
  turns: number;
  runs: number;
}

export interface TraceSeatBreakdown {
  seat: string;
  runs: number;
  turns: number;
  wall_ms: number;
  total_tokens: number;
  est_cost_usd: number;
  cost_share: number;
}

export interface TraceItemRow {
  item_id: string;
  title: string;
  state: string;
  kind?: string;
  run_count: number;
  turns: number;
  wall_ms: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
  total_tokens: number;
  cache_hit_rate: number;
  est_cost_usd: number;
  expensive_cost_usd: number;
  expensive_cost_share: number;
  models: TraceModelBreakdown[];
  last_run_at_ms: number;
  updated_at_ms: number;
  is_split_parent: boolean;
  is_split_child: boolean;
  split_child_count: number;
  blocked_by_count: number;
  blocks_count: number;
}

export interface TraceItemsData {
  items: TraceItemRow[];
  total_count: number;
}

export interface TraceRelatedItem {
  item_id: string;
  title: string;
  state: string;
  label?: string;
  kind?: string;
}

export interface TraceSplitInfo {
  is_parent: boolean;
  is_child: boolean;
  parent?: TraceRelatedItem;
  children: TraceRelatedItem[];
  blocked_by: TraceRelatedItem[];
  blocks: TraceRelatedItem[];
  note?: string;
}

export interface TraceDagNode {
  id: string;
  run_id: string;
  attempt: number;
  reused_from_attempt?: number;
  stage: string;
  kind: string;
  seat: string;
  backend: string;
  model: string;
  expensive: boolean;
  status: string;
  end_cause?: string;
  started_at_ms: number;
  finished_at_ms: number;
  wall_ms: number;
  turns: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
  total_tokens: number;
  est_cost_usd: number;
  cost_share: number;
  models: TraceModelBreakdown[];
  log_present: boolean;
}

export interface TraceDagEdge {
  id: string;
  source: string;
  target: string;
  kind: string;
}

export interface TraceDag {
  nodes: TraceDagNode[];
  edges: TraceDagEdge[];
}

// One Model or (Seat, Model) line of the spend breakdown; *_pct are shares of the item totals.
export interface TraceSpendRow {
  seat?: string;
  model: string;
  expensive: boolean;
  runs: number;
  turns: number;
  wall_ms: number;
  total_tokens: number;
  est_cost_usd: number;
  price_pct: number;
  tokens_pct: number;
  work_pct: number;
}

// A selected spend row; seat is null for a By Model selection.
export interface TraceSpendHighlight {
  seat: string | null;
  model: string;
}

export interface TraceItemDetailData {
  item: TraceItemRow;
  split_info: TraceSplitInfo;
  model_summary: TraceSpendRow[];
  seat_summary: TraceSeatBreakdown[];
  seat_model_summary: TraceSpendRow[];
  dag: TraceDag;
}

export interface TraceTimeBreakdown {
  total_wall_ms: number;
  model_think_ms: number;
  tool_wait_ms: number;
  overhead_ms: number;
}

export interface TraceSpan {
  id: string;
  parent_id?: string;
  turn_index: number;
  kind: "llm_turn" | "tool_call";
  name: string;
  label: string;
  model?: string;
  expensive?: boolean;
  started_at_ms: number;
  finished_at_ms: number;
  duration_ms: number;
  offset_ms: number;
  is_error?: boolean;
  is_slowest?: boolean;
  est_cost_usd?: number;
  input_tokens?: number;
  output_tokens?: number;
  cache_read?: number;
  args_preview?: string;
  result_preview?: string;
}

export interface TraceContextRead {
  path: string;
  read_count: number;
  lines_read: number;
  bytes_read: number;
  file_size_bytes: number | null;
  pct_of_file: number | null;
  file_exists: boolean;
  tools: string[];
  turn_indices: number[];
}

export interface TraceTurnSeriesPoint {
  turn_index: number;
  model: string;
  expensive: boolean;
  cache_read: number;
  fresh_input: number;
  output: number;
  cache_write: number;
  total_tokens: number;
  turn_cost_usd: number;
  cumulative_cost_usd: number;
  duration_ms: number;
}

export interface TraceToolCallDetail {
  id: string;
  name: string;
  arguments: string;
  result: string;
  result_bytes: number;
  truncated?: boolean;
  is_error?: boolean;
  duration_ms: number;
}

export interface TraceTurnTranscript {
  turn_index: number;
  model: string;
  expensive: boolean;
  started_at_ms: number;
  finished_at_ms: number;
  duration_ms: number;
  est_cost_usd: number;
  input_tokens: number;
  output_tokens: number;
  cache_read: number;
  cache_write: number;
  thinking?: string;
  text?: string;
  tool_calls: TraceToolCallDetail[];
}

export interface TraceRunDetailData {
  run_id: string;
  item_id: string;
  stage: string;
  seat: string;
  backend: string;
  model: string;
  expensive: boolean;
  status: string;
  started_at_ms: number;
  finished_at_ms: number;
  log_status: "present" | "absent" | "empty" | "unreadable";
  log_note?: string;
  time_breakdown: TraceTimeBreakdown;
  spans: TraceSpan[];
  context_reads: TraceContextRead[];
  series: TraceTurnSeriesPoint[];
  turns: TraceTurnTranscript[];
}

export function formatEstUSD(usd: number): string {
  if (!Number.isFinite(usd) || usd <= 0) return "$0.00";
  if (usd < 0.01) return `$${usd.toFixed(4)}`;
  if (usd < 10) return `$${usd.toFixed(2)}`;
  return `$${usd.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

export function formatTraceDuration(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) return "0ms";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  const secs = ms / 1000;
  if (secs < 60) return `${secs.toFixed(1)}s`;
  const mins = Math.floor(secs / 60);
  const rem = Math.round(secs % 60);
  if (mins < 60) return `${mins}m ${rem}s`;
  const hrs = Math.floor(mins / 60);
  return `${hrs}h ${mins % 60}m`;
}

export function formatTokensCompact(n: number): string {
  if (!Number.isFinite(n) || n <= 0) return "0";
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`;
  return String(Math.round(n));
}

export function formatBytesCompact(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return "0 B";
  if (bytes >= 1_048_576) return `${(bytes / 1_048_576).toFixed(1)} MB`;
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${Math.round(bytes)} B`;
}
