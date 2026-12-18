// Types and pure helpers for the priceless /benchmarks explorer. The shapes mirror the
// JSON the be1 routes (GET /api/v1/benchmarks/*) answer; no field here is a dollar amount.

export interface BenchMeta {
  run_id: string;
  source_dir: string;
  created_at: string;
  seat: string;
  node: string;
  dry_run: boolean;
  case_count: number;
  candidate_count: number;
  epistemic_state: string;
  note?: string;
}

export interface BenchListBody {
  searched_dirs: string[];
  runs: BenchMeta[];
}

export interface BenchSidecar {
  epistemic_state: string;
  note?: string;
}

export interface BenchCandidateRef {
  index: number;
  label: string;
  harness?: string;
  model?: string;
  thinking?: string;
}

export interface BenchTokens {
  input: number;
  cache_read: number;
  cache_write: number;
  output: number;
  reasoning: number;
  total: number;
}

export interface BenchLeaderRow extends BenchCandidateRef {
  cases: number;
  valid: number;
  agree: number;
  false_pass: number;
  false_reject: number;
  timeouts: number;
  no_footer: number;
  blocked: number;
  errors: number;
  pass_rate: number | null;
  real_defect_recall: number | null;
  false_alarm_rate: number | null;
  median_wall_ms: number | null;
  avg_wall_ms: number;
  tokens: BenchTokens;
  track2_avg_score?: number | null;
}

export interface BenchMatrixCell {
  candidate_index: number;
  label: string;
  status: string;
  verdict: string;
  error?: string;
}

export interface BenchMatrixRow {
  case_index: number;
  run_id: string;
  item_id: string;
  baseline_verdict: string;
  baseline_model: string;
  ground_truth_class: string;
  disagreement: boolean;
  cells: BenchMatrixCell[];
}

export interface BenchRunBody {
  meta: BenchMeta;
  provenance: Record<string, BenchSidecar>;
  candidates: BenchCandidateRef[];
  leaderboard: BenchLeaderRow[];
  cases: BenchMatrixRow[];
}

export interface BenchText {
  text: string;
  truncated: boolean;
  epistemic_state: string;
  note?: string;
}

export interface BenchCheck {
  command: string;
  exit_code: number | null;
  is_error: boolean;
  output: string;
}

export interface BenchTelemetry {
  accounting_provider: string;
  accounting_status: string;
  wall_ms?: number | null;
  turns?: number | null;
  tool_calls?: number | null;
  input_tokens?: number | null;
  cache_read_tokens?: number | null;
  cache_write_tokens?: number | null;
  output_tokens?: number | null;
  reasoning_tokens?: number | null;
}

export interface BenchCellBody {
  run_id: string;
  case: BenchMatrixRow;
  candidate: BenchCandidateRef;
  status: string;
  verdict: string;
  verdict_note?: string;
  committed: boolean;
  error?: string;
  wall_ms: number;
  tokens: number;
  telemetry?: BenchTelemetry;
  diff: BenchText;
  reasoning: BenchText;
  check_outputs: BenchCheck[];
  track2: BenchSidecar;
  calibration: BenchSidecar;
}

/** The matrix vocabulary: every cell is exactly one of these, never a blank. */
export type CellKind = "PASS" | "FAIL" | "BLOCKED" | "TIMEOUT" | "NO-FOOTER" | "ERROR" | "UNRECORDED";

export const CELL_SYMBOL: Record<CellKind, string> = {
  PASS: "✓",
  FAIL: "✗",
  BLOCKED: "⊘",
  TIMEOUT: "⏱",
  "NO-FOOTER": "∅",
  ERROR: "⚠",
  UNRECORDED: "?",
};

/** classifyCell maps a recorded cell to its matrix kind. Protocol statuses win over verdicts,
 * so a timed-out cell never reads as a FAIL. */
export function classifyCell(cell: { status: string; verdict: string } | undefined): CellKind {
  if (!cell) return "UNRECORDED";
  switch (cell.status) {
    case "ok":
      if (cell.verdict === "PASS") return "PASS";
      if (cell.verdict === "FAIL") return "FAIL";
      return "UNRECORDED";
    case "blocked":
      return "BLOCKED";
    case "timeout":
      return "TIMEOUT";
    case "no-footer":
      return "NO-FOOTER";
    case "absent":
      return "UNRECORDED";
    default:
      return "ERROR";
  }
}

export type ParetoX = "median_wall_ms" | "tokens_total";

export interface ParetoPoint {
  index: number;
  label: string;
  x: number;
  y: number;
}

/** paretoPoints returns the candidates that have both a recorded quality and a recorded
 * x value; a missing value is left out rather than drawn as zero. */
export function paretoPoints(rows: BenchLeaderRow[], x: ParetoX): { points: ParetoPoint[]; unplotted: string[] } {
  const points: ParetoPoint[] = [];
  const unplotted: string[] = [];
  for (const row of rows) {
    const xv = x === "median_wall_ms" ? row.median_wall_ms : row.tokens.total;
    if (row.pass_rate == null || xv == null) {
      unplotted.push(row.label);
      continue;
    }
    points.push({ index: row.index, label: row.label, x: xv, y: row.pass_rate });
  }
  return { points, unplotted };
}

/** paretoFrontier marks the non-dominated points: lower x is better, higher y is better. A
 * point is dominated when another is no worse on both axes and better on one. */
export function paretoFrontier(points: ParetoPoint[]): Set<number> {
  const frontier = new Set<number>();
  for (const p of points) {
    const dominated = points.some(q => q !== p && q.x <= p.x && q.y >= p.y && (q.x < p.x || q.y > p.y));
    if (!dominated) frontier.add(p.index);
  }
  return frontier;
}

export function pct(value: number | null | undefined): string {
  return value == null ? "unrecorded" : `${Math.round(value * 1000) / 10}%`;
}
