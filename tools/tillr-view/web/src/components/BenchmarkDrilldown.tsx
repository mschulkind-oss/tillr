// The side-by-side cell drill-down, styled after the /trace inspector. Left: the candidate's
// diff and check outputs. Right: verdict, extracted reasoning, Track 2, tokens by kind and
// calibration. Every absent figure is labelled `unrecorded`, never shown as zero.

import { EpistemicBadge } from "./EpistemicBadge";
import { useBenchmarkCellQuery } from "../models/queries";
import type { BenchSidecar, BenchTelemetry } from "../models/benchmarks";

function Unrecorded() {
  return <span className="bench-unrecorded" data-epistemic-state="unrecorded">UNRECORDED</span>;
}

function count(value: number | null | undefined) {
  return value == null ? <Unrecorded /> : value.toLocaleString();
}

/** The server marks a recorded Track 2 file that has no row for this cell only by a note; that
 * cell evaluation is unrecorded, so it is badged as such rather than as a recorded state. */
export function sidecarState(sidecar: BenchSidecar | undefined): string {
  if (!sidecar || !sidecar.epistemic_state) return "unrecorded";
  if (sidecar.note?.startsWith("no Track 2 row")) return "unrecorded";
  return sidecar.epistemic_state;
}

function SidecarLine({ name, sidecar }: { name: string; sidecar: BenchSidecar | undefined }) {
  const state = sidecarState(sidecar);
  return (
    <div className="bench-sidecar" data-sidecar={name}>
      <strong>{name}</strong> <span data-state={state}>{state === "unrecorded" ? <Unrecorded /> : <EpistemicBadge state={state} />}</span>
      {sidecar?.note ? <p className="bench-note">{sidecar.note}</p> : null}
    </div>
  );
}

function Tokens({ telemetry, total }: { telemetry: BenchTelemetry | undefined; total: number }) {
  // Without telemetry every kind is unrecorded; only the recorded aggregate total is shown.
  const t: Partial<BenchTelemetry> = telemetry ?? {};
  return (
    <table className="bench-tokens" aria-label="Token breakdown by kind">
      <tbody>
        <tr><th scope="row">input</th><td className="num">{count(t.input_tokens)}</td></tr>
        <tr><th scope="row">cache read</th><td className="num">{count(t.cache_read_tokens)}</td></tr>
        <tr><th scope="row">cache write</th><td className="num">{count(t.cache_write_tokens)}</td></tr>
        <tr><th scope="row">output</th><td className="num">{count(t.output_tokens)}</td></tr>
        <tr><th scope="row">reasoning</th><td className="num">{count(t.reasoning_tokens)}</td></tr>
        <tr><th scope="row">total</th><td className="num">{total > 0 ? total.toLocaleString() : <Unrecorded />}</td></tr>
      </tbody>
    </table>
  );
}

export function BenchmarkDrilldown({ runId, caseIndex, candidate, paused, onClose }: {
  runId: string; caseIndex: number; candidate: number; paused: boolean; onClose: () => void;
}) {
  const cell = useBenchmarkCellQuery(runId, caseIndex, candidate, paused);
  const data = cell.data?.data;
  return (
    <aside className="bench-drilldown trace-inspector" aria-label="Cell drill-down">
      <header className="bench-drilldown__head">
        <h2>Case {caseIndex} · {data?.candidate.label ?? `candidate ${candidate}`}</h2>
        <button type="button" onClick={onClose}>Close</button>
      </header>
      {cell.error ? <p role="alert">This cell could not be read: {cell.error.message}</p> : null}
      {!data ? (cell.error ? null : <p>Loading cell…</p>) : (
        <div className="bench-drilldown__split">
          <section className="bench-drilldown__left" aria-label="Candidate diff and checks">
            <h3>Candidate diff <EpistemicBadge state={data.diff.epistemic_state} />{data.diff.truncated ? <span className="bench-badge">truncated</span> : null}</h3>
            {data.diff.text ? <pre className="bench-code">{data.diff.text}</pre> : <p className="bench-note">No diff text: {data.diff.epistemic_state}.</p>}
            {data.diff.note ? <p className="bench-note">{data.diff.note}</p> : null}
            <h3>Check outputs</h3>
            {data.check_outputs.length === 0 ? <p><Unrecorded /> <span className="bench-note">no check outputs recorded for this cell</span></p> : data.check_outputs.map((check, i) => (
              <div className="bench-check" key={i}>
                <code>{check.command}</code> <span>exit {check.exit_code == null ? <Unrecorded /> : check.exit_code}</span>
                {check.is_error ? <span className="bench-badge bench-badge--errors">error</span> : null}
                <pre className="bench-code">{check.output}</pre>
              </div>
            ))}
          </section>
          <section className="bench-drilldown__right" aria-label="Verdict and evaluation">
            <h3>Verdict</h3>
            <p><strong data-verdict={data.verdict}>{data.status === "ok" ? data.verdict || <Unrecorded /> : data.status.toUpperCase()}</strong> <span className="bench-note">status {data.status}</span></p>
            {data.verdict_note ? <p className="bench-note">{data.verdict_note}</p> : null}
            {data.error ? <p className="bench-note">Error: {data.error}</p> : null}
            <h3>Extracted reasoning <EpistemicBadge state={data.reasoning.epistemic_state} />{data.reasoning.truncated ? <span className="bench-badge">truncated</span> : null}</h3>
            {data.reasoning.text ? <pre className="bench-code">{data.reasoning.text}</pre> : <p className="bench-note">No reasoning text: {data.reasoning.epistemic_state}.</p>}
            <h3>Track 2 evaluation</h3>
            <SidecarLine name="track2" sidecar={data.track2} />
            <h3>Token breakdown by kind</h3>
            <Tokens telemetry={data.telemetry} total={data.tokens} />
            <h3>Calibration</h3>
            <SidecarLine name="calibration" sidecar={data.calibration} />
          </section>
        </div>
      )}
    </aside>
  );
}
