// The priceless /benchmarks Observatory view: a run selector, provenance badges, a dense
// leaderboard, the Pareto chart, the case-by-model matrix and the cell drill-down. It shows
// tokens and latency only; no dollar figure is rendered anywhere on this page.

import { useState } from "react";
import { navigate } from "../models/route";
import { useBenchmarkRunQuery, useBenchmarksQuery } from "../models/queries";
import { pct, type BenchLeaderRow, type BenchRunBody, type BenchMeta } from "../models/benchmarks";
import { BenchmarkPareto } from "./BenchmarkPareto";
import { BenchmarkMatrix } from "./BenchmarkMatrix";
import { BenchmarkDrilldown } from "./BenchmarkDrilldown";

export function benchmarkURL(runId: string, query?: { caseIndex?: number; candidate?: number }): string {
  const base = `/benchmarks/${encodeURIComponent(runId)}`;
  if (query?.caseIndex == null || query.candidate == null) return base;
  return `${base}?case=${query.caseIndex}&candidate=${query.candidate}`;
}

/** Provenance badge: the sidecar's state, named as written. `unrecorded` is never a pass. */
export function ProvenanceBadge({ name, state }: { name: string; state: string | undefined }) {
  const shown = state ?? "unrecorded";
  return (
    <span className={`bench-provenance bench-provenance--${shown}`} data-provenance={name} data-state={shown}>
      {name}: {shown.toUpperCase()}
    </span>
  );
}

/** One protocol badge, kept apart from quality counts. The count is shown beside its word. */
export function ProtocolBadge({ kind, count }: { kind: "no-footer" | "timeout" | "blocked" | "errors"; count: number }) {
  const symbol = { "no-footer": "∅", timeout: "⏱", blocked: "⊘", errors: "⚠" }[kind];
  return (
    <span className={`bench-badge bench-badge--${kind}`} data-protocol={kind}>
      {symbol} {kind} {count}
    </span>
  );
}

function RunSelector({ runs, current }: { runs: BenchMeta[]; current: string | undefined }) {
  return (
    <label className="bench-selector">
      <span>Run</span>
      <select aria-label="Benchmark run" value={current ?? ""} onChange={event => navigate(benchmarkURL(event.target.value))}>
        <option value="" disabled>
          {runs.length ? "Choose a run" : "No runs found"}
        </option>
        {runs.map(run => (
          <option key={run.run_id} value={run.run_id}>
            {run.created_at} · {run.seat || "no seat"} / {run.node || "no node"} · {run.case_count} cases · {run.candidate_count} candidates
          </option>
        ))}
      </select>
    </label>
  );
}

function Leaderboard({ rows }: { rows: BenchLeaderRow[] }) {
  return (
    <table className="bench-leaderboard" aria-label="Leaderboard">
      <thead>
        <tr>
          <th>Candidate</th>
          <th>Pass rate</th>
          <th>Agree</th>
          <th>Recall</th>
          <th>False alarm</th>
          <th>Median latency</th>
          <th>Tokens (total)</th>
          <th>Protocol</th>
        </tr>
      </thead>
      <tbody>
        {rows.map(row => (
          <tr key={row.index}>
            <th scope="row">{row.label}</th>
            <td className="num">{pct(row.pass_rate)}</td>
            <td className="num">{row.agree}/{row.valid}</td>
            <td className="num">{pct(row.real_defect_recall)}</td>
            <td className="num">{pct(row.false_alarm_rate)}</td>
            <td className="num">{row.median_wall_ms == null ? "unrecorded" : `${row.median_wall_ms} ms`}</td>
            <td className="num">{row.tokens.total.toLocaleString()}</td>
            <td className="bench-protocol">
              <ProtocolBadge kind="no-footer" count={row.no_footer} />
              <ProtocolBadge kind="timeout" count={row.timeouts} />
              <ProtocolBadge kind="blocked" count={row.blocked} />
              <ProtocolBadge kind="errors" count={row.errors} />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function RunView({ run, route, paused }: { run: BenchRunBody; route: string; paused: boolean }) {
  const params = new URLSearchParams(route.split("?")[1]);
  const caseIndex = params.get("case") != null ? Number(params.get("case")) : null;
  const candidate = params.get("candidate") != null ? Number(params.get("candidate")) : null;
  const [disagreementsOnly, setDisagreementsOnly] = useState(false);
  const [xAxis, setXAxis] = useState<"median_wall_ms" | "tokens_total">("median_wall_ms");
  const runId = run.meta.run_id;
  const open = caseIndex != null && candidate != null && Number.isInteger(caseIndex) && Number.isInteger(candidate);
  return (
    <>
      <div className="bench-provenance-row" aria-label="Provenance">
        <ProvenanceBadge name="Ground truth" state={run.provenance?.ground_truth?.epistemic_state} />
        <ProvenanceBadge name="Track 2" state={run.provenance?.track2?.epistemic_state} />
        <ProvenanceBadge name="Calibration" state={run.provenance?.calibration?.epistemic_state} />
        {run.meta.dry_run ? <span className="bench-badge">dry run</span> : null}
      </div>
      <section aria-label="Leaderboard">
        <Leaderboard rows={run.leaderboard} />
      </section>
      <section aria-label="Pareto frontier">
        <label className="bench-axis">
          <span>Latency / tokens axis</span>
          <select aria-label="Pareto x axis" value={xAxis} onChange={event => setXAxis(event.target.value as typeof xAxis)}>
            <option value="median_wall_ms">Median latency</option>
            <option value="tokens_total">Total tokens</option>
          </select>
        </label>
        <BenchmarkPareto rows={run.leaderboard} x={xAxis} />
      </section>
      <section aria-label="Case by model matrix">
        <label className="bench-filter">
          <input type="checkbox" checked={disagreementsOnly} onChange={event => setDisagreementsOnly(event.target.checked)} />
          Disagreements only
        </label>
        <BenchmarkMatrix
          runId={runId}
          candidates={run.candidates}
          cases={run.cases}
          disagreementsOnly={disagreementsOnly}
          selected={open ? { caseIndex: caseIndex as number, candidate: candidate as number } : undefined}
          onSelect={(c, k) => navigate(benchmarkURL(runId, { caseIndex: c, candidate: k }))}
        />
      </section>
      {open ? (
        <BenchmarkDrilldown
          runId={runId}
          caseIndex={caseIndex as number}
          candidate={candidate as number}
          paused={paused}
          onClose={() => navigate(benchmarkURL(runId))}
        />
      ) : null}
    </>
  );
}

export function BenchmarksPage({ runId, route, paused = false }: { runId?: string; route: string; paused?: boolean }) {
  const list = useBenchmarksQuery(true, paused);
  const run = useBenchmarkRunQuery(runId ?? null, paused);
  const runs = list.data?.data.runs ?? [];
  return (
    <main className="bench-page" aria-label="Benchmarks">
      <header className="bench-header">
        <h1>Benchmarks</h1>
        <RunSelector runs={runs} current={runId} />
      </header>
      {list.error ? <p role="alert">Benchmark runs could not be read: {list.error.message}</p> : null}
      {!runId ? (
        <p className="bench-empty">{list.data ? "Choose a benchmark run to explore." : "Loading runs…"}</p>
      ) : run.error ? (
        <p role="alert">Run {runId} could not be read: {run.error.message}</p>
      ) : run.data ? (
        <RunView run={run.data.data} route={route} paused={paused} />
      ) : (
        <p>Loading run…</p>
      )}
    </main>
  );
}
