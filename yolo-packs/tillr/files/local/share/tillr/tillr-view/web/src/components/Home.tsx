import { useState } from "react";
import { formatFinishedByState, localTime } from "../models/board";
import { formatSnapshotLaneSummary } from "../models/lanes";
import { formatRunningWorkSummaryLine } from "./RunningWork";
import { loopAlive } from "../models/loop";
import type {
  ControlRoomAnomaly,
  ControlRoomCapacity,
  ControlRoomData,
  ControlRoomEfficiencyRow,
  ControlRoomMetric,
  ControlRoomThroughputRow,
  DrainSummary,
  HostedCiTarget,
  PassRow,
  SnapshotData,
  WaitingRow,
} from "../models/types";
import { ClassState, EntityLink, type EntityKind } from "./EntityLink";
import { PartialIndicator } from "./PartialIndicator";
import { RefusalState, refusalCode } from "./RefusalState";
import { StateGlyph } from "./StateGlyph";

export function passStamp(ms: number): string {
  return new Date(ms).toISOString().replace(/[-:]/g, "").replace(/\.\d{3}Z$/, "Z");
}

export function passCounts(pass: PassRow): string {
  const counts = new Map<string, number>();
  for (const decision of pass.decisions ?? []) counts.set(decision.action, (counts.get(decision.action) ?? 0) + 1);
  const rest = [...counts].filter(([action]) => action !== "dispatch" && action !== "hold");
  return `${counts.get("dispatch") ?? 0} dispatched · ${counts.get("hold") ?? 0} held` + rest.map(([action, count]) => ` · ${count} ${action}`).join("");
}

export function newestPasses(passes: PassRow[]): PassRow[] {
  return [...passes].sort((a, b) => b.dispatched_at_ms - a.dispatched_at_ms);
}

const STOP_GUIDANCE: Record<string, string> = {
  "queue-drained": "restart: tillr-drain loop, after a hold moves",
  "lanes-leased": "release the retained lane with tillr run release before restarting",
  "operator-stop": "restart only when the operator wants processing resumed",
  "host-boundary-violation": "inspect the boundary violation; do not retry the offending run",
  "stalled": "inspect the stalled check and its watchdog observations",
  "gate-stall-rerun": "same candidate reruns when fewer gates are in flight or none other are",
  "gate-stalled": "diagnose the stalled check and clear the item fault",
  "gate-harness-error": "repair the gate harness before restarting",
  "fault": "Owner must recover the missing stop explanation before restarting",
};

/** Shares the header's recorded-session rule: running runs alone never prove loop liveness. */
export function LoopSummary({ drain, passes, error, readError, snapshot, now = Date.now() }: {
  drain?: DrainSummary; passes?: PassRow[]; error?: Error | null; snapshot?: SnapshotData; now?: number;
  /** The snapshot read's failure. Without a snapshot there is no drain summary, and the
   * absence of one is not a fact about the loop: it is drawn as the failure it is. */
  readError?: Error | null;
}) {
  if (drain === undefined) {
    return <section className="loop-summary" aria-label="Loop summary">
      {readError
        ? <div className="loop-summary__state" role="alert"><ClassState value="alarm" /><span>could not read the store: {readError.message}</span></div>
        : <div className="loop-summary__state" role="status"><span>Reading the store…</span></div>}
    </section>;
  }
  const session = drain?.session;
  const ended = session != null && session.ended_at_ms !== null;
  const alive = loopAlive(drain, now);
  const stopOlderThanSession = session != null && session.ended_at_ms === null && drain?.stop != null &&
    drain.stop.at_ms < Math.max(session.started_at_ms, session.refreshed_at_ms);
  const stop = alive || stopOlderThanSession ? null : drain?.stop;
  const repeated = drain?.repeated_stop;
  const state = stop || ended ? "stopped" : alive ? "moving" : "not known";
  const latest = newestPasses(passes ?? [])[0];
  const runningSummary = snapshot?.running_work ? formatRunningWorkSummaryLine(snapshot.running_work) : null;
  const laneSummary = !runningSummary && snapshot?.lanes ? formatSnapshotLaneSummary(snapshot.lanes, session?.lanes) : null;
  const finishedSummary = formatFinishedByState(snapshot?.finished_by_state);
  return <section className="loop-summary" aria-label="Loop summary">
    <div className="loop-summary__state"><ClassState value={state} />
      <span>{alive ? "Loop alive: the recorded heartbeat is current." : "no loop is running"}</span>
      {stop ? <span>stopped since {localTime(stop.at_ms)} · <EntityText value={stop.item_id || "no single item (loop-wide)"} snapshot={snapshot} passes={passes} /> · {stop.step} · {stop.sentence} Next: {stop.next}</span> : <>
        <span>{ended ? drain?.last_stop_reason || "stop reason not recorded" : alive ? "watch the next pass" : drain?.session_note || "No session recorded."}</span>
        {!alive && ended ? <span>Stop explanation not recorded. {STOP_GUIDANCE[drain?.last_stop_reason ?? ""] ?? "Owner updates the reader for this stop reason before restarting"}</span> : null}
      </>}
    </div>
    {drain?.release_mode?.enabled ? <p className="loop-summary__release-mode" role="status">
      <strong>Release stabilization mode (v1):</strong> holding new ordinary merges to trunk until the heavy gate passes cleanly.
    </p> : null}
    {drain?.release_mode?.cutoff ? <p className="loop-summary__release-mode" role="status">
      <strong>Release cutoff ({drain.release_mode.cutoff.target}):</strong> holding ordinary items ranked after <code>{drain.release_mode.cutoff.rank}</code>
      {drain.release_mode.cutoff.milestone ? <> (milestone {drain.release_mode.cutoff.milestone})</> : null}.
    </p> : null}
    {repeated ? <p className="loop-summary__repeated" role="status">
      <strong>{alive ? "Stuck drain (restarted after repeated exits)" : "Stuck drain"}:</strong>{" "}
      loop exited {repeated.count} times in a row ({repeated.reason}{repeated.detail ? `: ${repeated.detail}` : ""}) ·{" "}
      {localTime(repeated.first_at_ms)}..{localTime(repeated.last_at_ms)} ·{" "}
      Next: <EntityText value={repeated.next} snapshot={snapshot} passes={passes} />
    </p> : null}
    {!alive && drain?.stop_note ? <p><EntityText value={drain.stop_note} snapshot={snapshot} passes={passes} /></p> : null}
    {error ? <p role="alert">Passes refused: {error.message}</p> : latest ? <>
      <p>{latest.stop || "stop not recorded"} · {latest.detail ? <q><EntityText value={latest.detail} snapshot={snapshot} passes={passes} /></q> : "stop detail not recorded"}</p>
      <p>last pass <EntityLink kind="pass" id={passStamp(latest.dispatched_at_ms)} /> → {passCounts(latest)}</p>
    </> : <p>{passes ? "No pass recorded." : "Reading passes…"}</p>}
    {session ? <p>started {localTime(session.started_at_ms)} · last heartbeat {localTime(session.refreshed_at_ms)}</p> : null}
    {runningSummary ? <p className="loop-summary__lanes">running: {runningSummary}</p> : laneSummary ? <p className="loop-summary__lanes">lanes: {laneSummary}</p> : null}
    {finishedSummary ? <p className="loop-summary__finished">finished: {finishedSummary}</p> : null}
    <p>session {session ? <a className="session-link" href={`/passes?session=${encodeURIComponent(session.session_id)}`}><code>{session.session_id}</code></a> : "not recorded"}</p>
  </section>;
}

/** The waiting route mixes prose and references in mover. Match known identities exactly;
 * retain common dangling references as links rather than dropping unknown store entities. */
export function EntityText({ value, snapshot, rows = [], passes = [] }: { value: string; snapshot?: SnapshotData; rows?: WaitingRow[]; passes?: PassRow[] }) {
  const known = new Map<string, EntityKind>();
  for (const pass of passes) for (const decision of pass.decisions ?? []) {
    known.set(decision.item_id, "item");
    if (decision.lane_id) known.set(decision.lane_id, "lane");
    if (decision.run_id) known.set(decision.run_id, "run");
  }
  for (const row of rows) if (row.item_id) known.set(row.item_id, "item");
  for (const item of snapshot?.items ?? []) {
    known.set(item.item_id, "item");
    if (item.latest_run) known.set(item.latest_run.run_id, "run");
  }
  for (const lane of snapshot?.lanes ?? []) {
    known.set(lane.lane_id, "lane");
    if (lane.run_id) known.set(lane.run_id, "run");
  }
  const escaped = [...known.keys()].sort((a, b) => b.length - a.length).map(id => id.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  const pattern = new RegExp(`(${[...escaped, "(?:item|run|lane|landing)[-_][\\w.-]+", "OQ-[\\w.-]+", "docs/[\\w./-]+\\.md", "(?:go-test|vitest|fork-replay):[\\w.-]+"].join("|")})`, "g");
  return <>{value.split(pattern).map((part, index) => {
    const kind = known.get(part) ?? (/^item[-_]/.test(part) ? "item" : /^run[-_]/.test(part) ? "run" : /^lane[-_]/.test(part) ? "lane" : /^landing[-_]/.test(part) ? "landing" : part.startsWith("OQ-") ? "question" : part.startsWith("docs/") ? "doc" : /^(go-test|vitest|fork-replay):/.test(part) ? "check" : null);
    return kind ? <EntityLink key={index} kind={kind} id={part} /> : part;
  })}</>;
}

const IDLE_REASON_LABELS: Record<string, string> = {
  trunk_repair_lock: "trunk repair",
  path_fence: "overlapping paths",
  dependency_wait: "dependency wait",
  owner_wait: "owner wait",
  backend_alarm: "backend alarm",
  no_eligible_work: "no eligible work",
  other: "other",
};

const IDLE_REASON_ORDER = [
  "trunk_repair_lock",
  "path_fence",
  "dependency_wait",
  "owner_wait",
  "backend_alarm",
  "no_eligible_work",
  "other",
];

function formatIdleBreakdown(capacity: ControlRoomCapacity): string {
  if (!capacity.available) return "Slot attribution unavailable";
  const parts: string[] = [];
  for (const key of IDLE_REASON_ORDER) {
    const count = capacity.idle_reasons[key] ?? 0;
    if (count > 0) {
      parts.push(`${count} ${IDLE_REASON_LABELS[key] ?? key}`);
    }
  }
  for (const [key, count] of Object.entries(capacity.idle_reasons)) {
    if (!IDLE_REASON_ORDER.includes(key) && count > 0) {
      parts.push(`${count} ${IDLE_REASON_LABELS[key] ?? key}`);
    }
  }
  return parts.length > 0 ? parts.join(" · ") : "All slots active";
}

function formatDurationMs(ms: number | null | undefined): string {
  if (ms == null || !Number.isFinite(ms) || ms < 0) return "—";
  if (ms < 1000) return `${Math.round(ms)}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  return `${(ms / 60_000).toFixed(1)}m`;
}

function formatRate(rate: number | null | undefined): string {
  if (rate == null || !Number.isFinite(rate)) return "—";
  return `${(rate * 100).toFixed(1)}%`;
}

function formatSignedDelta(n: number): string {
  if (!Number.isFinite(n)) return "—";
  if (n > 0) return `+${n}`;
  return `${n}`;
}

function formatActiveMix(byMilestone: Record<string, number>, byCategory: Record<string, number>): string {
  const parts: string[] = [];
  for (const [milestone, count] of Object.entries(byMilestone)) {
    if (count > 0) parts.push(`${count} ${milestone}`);
  }
  if (parts.length > 0) return parts.join(" · ");
  const catLabels: Record<string, string> = {
    feature: "Feature",
    fix: "Fix",
    doc: "Doc",
    maintenance: "Maintenance",
  };
  for (const [cat, count] of Object.entries(byCategory)) {
    if (count > 0) parts.push(`${count} ${catLabels[cat] ?? cat}`);
  }
  return parts.join(" · ");
}

function StatusBadge({
  tone,
  glyph,
  label,
}: {
  tone: "healthy" | "warning" | "alarm" | "unknown" | "active";
  glyph: string;
  label: string;
}) {
  return (
    <span className={`pulse-status pulse-status--${tone}`} data-status={tone}>
      <StateGlyph state={glyph} />
      <span>{label}</span>
    </span>
  );
}

function HostedCiChips({ targets }: { targets?: HostedCiTarget[] }) {
  if (!targets || targets.length === 0) return null;
  return (
    <div className="pulse-ci-list">
      {targets.map((t) => {
        const name = t.workflow || t.target;
        const failed = Boolean(t.probe_error) || (Boolean(t.conclusion) && t.conclusion !== "success");
        const passed = !t.probe_error && t.conclusion === "success";
        const tone = failed ? "alarm" : passed ? "healthy" : "unknown";
        const glyph = failed ? "alarm" : passed ? "landed" : "not known";
        const label = failed
          ? `CI: failing (${name})`
          : passed
            ? `CI: passing (${name})`
            : `CI: pending (${name})`;
        return (
          <span key={t.target} className={`pulse-ci-chip pulse-ci-chip--${tone}`}>
            <StateGlyph state={glyph} />
            <span>{label}</span>
          </span>
        );
      })}
    </div>
  );
}

function anomalyGlyph(severity: string): { tone: "alarm" | "warning"; glyph: string } {
  if (severity === "high" || severity === "critical" || severity === "error") {
    return { tone: "alarm", glyph: "alarm" };
  }
  return { tone: "warning", glyph: "needs you" };
}

function MetricCell({
  value,
  metric,
  label,
}: {
  value: string;
  metric: ControlRoomMetric;
  label: string;
}) {
  return (
    <div className="pulse-metric">
      <span className="pulse-metric__label muted">{label}</span>
      <span className="pulse-metric__value">
        {value}
        <PartialIndicator partial={metric.partial} />
      </span>
    </div>
  );
}

export interface HomeProps {
  controlRoom?: ControlRoomData;
  controlRoomError?: Error | null;
  snapshot?: SnapshotData;
  vantageBaseUrl?: string;
}

/** Tier 1 single-viewport Pulse (`/`) screen. */
export function Home({
  controlRoom,
  controlRoomError,
  snapshot,
  vantageBaseUrl = "",
}: HomeProps) {
  const [velocityWindow, setVelocityWindow] = useState<"2h" | "6h" | "24h">("24h");

  if (controlRoomError) {
    return (
      <main className="pulse" aria-label="Pulse">
        <RefusalState code={refusalCode(controlRoomError)} message={controlRoomError.message} />
      </main>
    );
  }

  if (!controlRoom) {
    return (
      <main className="pulse" aria-label="Pulse">
        <h1>Pulse</h1>
        <p role="status">Reading control room…</p>
      </main>
    );
  }

  const { trunk, capacity, alerts, oq_runway, active_work, throughput, efficiency, hosted_ci, anomalies, queue_front, landed_velocity } =
    controlRoom;
  const velocitySeries = landed_velocity?.[velocityWindow] ?? landed_velocity?.["24h"];

  const trunkTone = trunk.state === "green" ? "healthy" : trunk.state === "red" ? "alarm" : "unknown";
  const trunkGlyph = trunk.state === "green" ? "landed" : trunk.state === "red" ? "alarm" : "not known";
  const trunkLabel = trunk.state === "green" ? "Green" : trunk.state === "red" ? "Red" : "Unknown";

  const capTone =
    capacity.active_ordinary > 0
      ? "active"
      : (capacity.idle_reasons.trunk_repair_lock ?? 0) > 0 || (capacity.idle_reasons.backend_alarm ?? 0) > 0
        ? "warning"
        : "healthy";
  const capGlyph =
    capacity.active_ordinary > 0
      ? "working"
      : capTone === "warning"
        ? "blocked"
        : "ready";
  const capLabel =
    capacity.active_ordinary > 0
      ? "Active"
      : capTone === "warning"
        ? "Constrained"
        : "Idle";

  const alertsUnhandled = alerts.unhandled > 0;
  const alertsTone = alerts.absent
    ? "unknown"
    : alertsUnhandled
      ? "alarm"
      : alerts.active > 0
        ? "warning"
        : "healthy";
  const alertsGlyph = alerts.absent
    ? "not known"
    : alertsUnhandled
      ? "alarm"
      : alerts.active > 0
        ? "working"
        : "landed";
  const alertsLabel = alerts.absent
    ? "Unavailable"
    : alertsUnhandled
      ? `${alerts.unhandled} Unhandled`
      : alerts.active > 0
        ? "Being handled"
        : "Clear";

  const profileName = snapshot?.drain_summary?.profile?.profile;
  const blocker = oq_runway.highest_impact_blocker;
  const vantageHref = blocker?.vantage_url || vantageBaseUrl || "/queue?tab=owner-blocked";
  const vantageExternal = Boolean(blocker?.vantage_url || vantageBaseUrl);
  const activeMix = formatActiveMix(active_work.by_milestone, active_work.by_category);

  const row24h = throughput.find((r) => r.window === "24h");
  const isFreshEmpty =
    controlRoom.empty ||
    (active_work.active_runs === 0 &&
      oq_runway.total_queue_ready === 0 &&
      oq_runway.held_on_open_rulings === 0 &&
      (row24h?.landings_total ?? 0) === 0 &&
      alerts.active === 0);

  return (
    <main className="pulse" aria-label="Pulse">
      <header className="pulse__head">
        <h1>Pulse</h1>
        <p className="pulse__subtitle muted">
          Is the system healthy, and what needs you?
        </p>
      </header>

      {isFreshEmpty ? (
        <div className="pulse-empty-banner" role="status">
          <StateGlyph state="landed" />
          <span>Queue is empty; 0 active lanes; no landings in the last 24h.</span>
        </div>
      ) : null}

      {/* Row 1: System Health Row */}
      <section className="pulse-row pulse-row--health" aria-label="System Health">
        <a className={`pulse-card ${trunk.state === "red" ? "pulse-card--alarm" : ""}`} href="/trunk">
          <div className="pulse-card__head">
            <h2>Trunk &amp; Push</h2>
            <StatusBadge tone={trunkTone} glyph={trunkGlyph} label={trunkLabel} />
          </div>
          <div className="pulse-card__body">
            {trunk.state === "red" ? (
              <p className="pulse-card__primary">
                {trunk.failing_checks.length > 0
                  ? `Failing: ${trunk.failing_checks.join(", ")}`
                  : "Trunk checks failing"}
                {trunk.red_sha ? ` (${trunk.red_sha.slice(0, 7)})` : ""}
              </p>
            ) : trunk.state === "green" ? (
              <p className="pulse-card__primary">Main checks green</p>
            ) : (
              <p className="pulse-card__primary">Trunk status not yet recorded</p>
            )}
            <HostedCiChips targets={hosted_ci} />
          </div>
        </a>

        <a className="pulse-card" href="/queue">
          <div className="pulse-card__head">
            <h2>Capacity &amp; Bottleneck</h2>
            <StatusBadge tone={capTone} glyph={capGlyph} label={capLabel} />
          </div>
          <div className="pulse-card__body">
            <p className="pulse-card__metric">
              <strong>
                {capacity.active_ordinary} / {capacity.lane_cap}
              </strong>{" "}
              active
              {capacity.active_express > 0 ? ` · ${capacity.active_express} express` : ""}
              <PartialIndicator partial={capacity.partial || !capacity.available} />
            </p>
            <p className="pulse-card__detail muted">{formatIdleBreakdown(capacity)}</p>
          </div>
        </a>

        <a
          className={`pulse-card ${alertsUnhandled ? "pulse-card--alarm" : ""}`}
          href="/alerts"
          data-unhandled-alerts={alertsUnhandled ? "true" : "false"}
        >
          <div className="pulse-card__head">
            <h2>Alerts &amp; Backends</h2>
            <StatusBadge tone={alertsTone} glyph={alertsGlyph} label={alertsLabel} />
          </div>
          <div className="pulse-card__body">
            {alerts.absent ? (
              <p className="pulse-card__primary">Alerts unavailable</p>
            ) : alerts.active === 0 ? (
              <p className="pulse-card__primary">0 active alerts</p>
            ) : (
              <p className="pulse-card__primary">
                {alerts.active} active: {alerts.being_fixed} being fixed, {alerts.fix_queued} fix queued,{" "}
                {alerts.triaging} triaging, {alerts.unhandled} unhandled
              </p>
            )}
            {profileName ? (
              <p className="pulse-card__detail muted">Seat profile: {profileName}</p>
            ) : (
              <p className="pulse-card__detail muted">Click to inspect alert handling</p>
            )}
          </div>
        </a>
      </section>

      {/* Row 2: Attention Row */}
      <section className="pulse-row pulse-row--attention" aria-label="Attention">
        <article className="pulse-card pulse-card--attention">
          <div className="pulse-card__head">
            <h2>
              <a className="pulse-card__title-link" href="/queue?tab=owner-blocked">
                OQ Runway &amp; Owner Blockers
              </a>
            </h2>
            <a
              className="pulse-vantage-link"
              href={vantageHref}
              {...(vantageExternal ? { target: "_blank", rel: "noopener noreferrer" } : {})}
            >
              Open Vantage ↗
            </a>
          </div>

          {oq_runway.vantage_unavailable ? (
            <div className="pulse-warning" role="alert">
              <StateGlyph state="alarm" />
              <span>Design question counts unavailable — Vantage index could not be read.</span>
            </div>
          ) : null}

          <div className="pulse-runway">
            <div className="pulse-runway__stat">
              <span className="pulse-runway__num">{oq_runway.before_first_skip}</span>
              <span className="pulse-runway__label muted">Before first skip</span>
            </div>
            <div className="pulse-runway__stat">
              <span className="pulse-runway__num">{oq_runway.current_milestone_ready}</span>
              <span className="pulse-runway__label muted">
                Current milestone{oq_runway.current_milestone ? ` (${oq_runway.current_milestone})` : ""}
              </span>
            </div>
            <div className="pulse-runway__stat">
              <span className="pulse-runway__num">{oq_runway.total_queue_ready}</span>
              <span className="pulse-runway__label muted">Total queue ready</span>
            </div>
            <div className="pulse-runway__stat">
              <span className="pulse-runway__num">{oq_runway.held_on_open_rulings}</span>
              <span className="pulse-runway__label muted">Held on open rulings</span>
            </div>
          </div>

          {blocker ? (
            <div className="pulse-blocker">
              <span className="pulse-blocker__label muted">Highest-impact blocker:</span>{" "}
              <a href={`/item/${encodeURIComponent(blocker.item_id)}`}>
                {blocker.item_title || "Blocked item"}
              </a>
              {blocker.question_id ? ` · ${blocker.question_id}` : ""}
              {blocker.impact_count > 0 ? ` (${blocker.impact_count} held)` : ""}
            </div>
          ) : !oq_runway.vantage_unavailable && oq_runway.held_on_open_rulings === 0 ? (
            <p className="pulse-card__detail muted">Nothing waiting on you.</p>
          ) : null}
        </article>

        <article className="pulse-card pulse-card--attention">
          <div className="pulse-card__head">
            <h2>
              <a className="pulse-card__title-link" href="/queue">
                Active Work &amp; Anomalies
              </a>
            </h2>
            <StatusBadge
              tone={anomalies.length > 0 ? "warning" : "healthy"}
              glyph={anomalies.length > 0 ? "needs you" : "landed"}
              label={
                anomalies.length > 0
                  ? `${anomalies.length} ${anomalies.length === 1 ? "Anomaly" : "Anomalies"}`
                  : "Normal"
              }
            />
          </div>

          <p className="pulse-card__primary">
            <strong>{active_work.active_runs}</strong> active
            {activeMix ? ` · ${activeMix}` : ""}
          </p>

          {anomalies.length === 0 ? (
            <p className="pulse-card__detail muted">No anomalies flagged.</p>
          ) : (
            <ul className="pulse-anomalies">
              {anomalies.slice(0, 4).map((anomaly: ControlRoomAnomaly, idx: number) => {
                const { tone, glyph } = anomalyGlyph(anomaly.severity);
                return (
                  <li key={`${anomaly.class}:${anomaly.target_id}:${idx}`}>
                    <a
                      className={`pulse-anomaly-link pulse-anomaly-link--${tone}`}
                      href={anomaly.deep_link || "/queue"}
                    >
                      <StateGlyph state={glyph} />
                      <span>{anomaly.headline}</span>
                    </a>
                  </li>
                );
              })}
            </ul>
          )}
        </article>
      </section>

      {/* Row 3: Outcomes Row */}
      <section className="pulse-row pulse-row--outcomes" aria-label="Outcomes">
        <a className="pulse-card pulse-card--outcomes" href="/trunk">
          <div className="pulse-card__head">
            <h2>Throughput &amp; Queue</h2>
            <span className="pulse-card__link-hint muted">Trunk &amp; Releases →</span>
          </div>

          {throughput.length === 0 ? (
            <p className="pulse-card__detail muted">No throughput history yet.</p>
          ) : (
            <div className="pulse-grid" role="grid" aria-label="Throughput and queue by window">
              <div className="pulse-grid__row pulse-grid__row--head" role="row">
                <span role="columnheader">Window</span>
                <span role="columnheader">Features</span>
                <span role="columnheader">Fixes</span>
                <span role="columnheader">Docs</span>
                <span role="columnheader">Added</span>
                <span role="columnheader">Net queue</span>
              </div>
              {throughput.map((row: ControlRoomThroughputRow) => (
                <div className="pulse-grid__row" role="row" key={row.window}>
                  <span role="rowheader" className="pulse-grid__win">
                    {row.window}
                    <PartialIndicator partial={row.partial} />
                  </span>
                  <span role="gridcell">{row.landings_feature}</span>
                  <span role="gridcell">{row.landings_fix}</span>
                  <span role="gridcell">{row.landings_doc}</span>
                  <span role="gridcell">{row.items_added}</span>
                  <span role="gridcell">
                    {row.queue_start} → {row.queue_now} ({formatSignedDelta(row.net_queue_change)})
                  </span>
                </div>
              ))}
            </div>
          )}
        </a>

        <a className="pulse-card pulse-card--outcomes" href="/performance">
          <div className="pulse-card__head">
            <h2>Speed &amp; Efficiency</h2>
            <span className="pulse-card__link-hint muted">Performance →</span>
          </div>

          {efficiency.length === 0 ? (
            <p className="pulse-card__detail muted">No efficiency metrics yet.</p>
          ) : (
            <div className="pulse-efficiency">
              {efficiency.map((row: ControlRoomEfficiencyRow) => (
                <div className="pulse-efficiency__window" key={row.window} data-window={row.window}>
                  <div className="pulse-efficiency__win-head">
                    <strong>{row.window}</strong>
                    <PartialIndicator partial={row.partial} />
                  </div>
                  <div className="pulse-efficiency__metrics">
                    <MetricCell
                      label="Gate CPU med"
                      value={formatDurationMs(row.gate_cpu_median_ms.value)}
                      metric={row.gate_cpu_median_ms}
                    />
                    <MetricCell
                      label="Over-budget"
                      value={formatRate(row.over_budget_rate.value)}
                      metric={row.over_budget_rate}
                    />
                    <MetricCell
                      label="Goodput"
                      value={formatRate(row.spend_goodput.value)}
                      metric={row.spend_goodput}
                    />
                    <MetricCell
                      label="Wheel-spin"
                      value={formatRate(row.wheel_spin_rate.value)}
                      metric={row.wheel_spin_rate}
                    />
                    <div className="pulse-metric">
                      <span className="pulse-metric__label muted">Contention</span>
                      <span className="pulse-metric__value">
                        {row.rebase_rejudge_contention.count}
                        <PartialIndicator partial={row.rebase_rejudge_contention.partial} />
                      </span>
                    </div>
                  </div>
                </div>
              ))}
            </div>
          )}
        </a>

        {(queue_front || landed_velocity) ? (
          <article className="pulse-card pulse-card--outcomes" aria-label="Queue Front & Velocity">
            <div className="pulse-card__head">
              <h2>
                <a className="pulse-card__title-link" href="/queue">
                  Queue Front &amp; Velocity
                </a>
              </h2>
              <a className="pulse-card__link-hint muted" href="/queue">
                Queue &amp; Priorities →
              </a>
            </div>

            <div className="pulse-velocity">
              {queue_front ? (
                <div className="pulse-velocity__section">
                  <span className="pulse-velocity__label muted">
                    Top-{queue_front.limit || 25} front
                    {queue_front.total_in_queue > queue_front.top_n
                      ? ` (${queue_front.top_n}/${queue_front.total_in_queue})`
                      : ` (${queue_front.top_n})`}
                  </span>
                  {queue_front.by_milestone.length === 0 ? (
                    <span className="pulse-card__detail muted">Queue is empty.</span>
                  ) : (
                    <div className="pulse-front-chips">
                      {queue_front.by_milestone.map((row) => (
                        <a
                          key={row.milestone}
                          className="pulse-front-chip"
                          href={`/queue?milestone=${encodeURIComponent(row.milestone)}`}
                        >
                          <strong>{row.count}</strong> {row.milestone}
                        </a>
                      ))}
                    </div>
                  )}
                </div>
              ) : null}

              {landed_velocity ? (
                <div className="pulse-velocity__section">
                  <div className="pulse-velocity__bar">
                    <span className="pulse-velocity__label muted">
                      {velocitySeries ? (
                        <>
                          <strong>{velocitySeries.total_landed}</strong> landed ({velocitySeries.window})
                          <PartialIndicator partial={velocitySeries.partial} />
                        </>
                      ) : (
                        "Landed velocity"
                      )}
                    </span>
                    <div className="pulse-velocity__windows" role="group" aria-label="Pulse landed velocity window">
                      {(["2h", "6h", "24h"] as const).map((w) => (
                        <button
                          key={w}
                          type="button"
                          className={`pulse-velocity__win-btn${velocityWindow === w ? " pulse-velocity__win-btn--active" : ""}`}
                          aria-pressed={velocityWindow === w}
                          disabled={landed_velocity[w] === undefined}
                          onClick={() => setVelocityWindow(w)}
                        >
                          {w}
                        </button>
                      ))}
                    </div>
                  </div>
                  {!velocitySeries || velocitySeries.by_milestone.length === 0 ? (
                    <span className="pulse-card__detail muted">No landings in {velocitySeries?.window ?? velocityWindow}.</span>
                  ) : (
                    <div className="pulse-front-chips">
                      {velocitySeries.by_milestone.map((row) => (
                        <a
                          key={row.milestone}
                          className="pulse-front-chip"
                          href={`/queue?milestone=${encodeURIComponent(row.milestone)}`}
                        >
                          <strong>{row.count}</strong> {row.milestone}
                        </a>
                      ))}
                    </div>
                  )}
                </div>
              ) : null}
            </div>
          </article>
        ) : null}
      </section>
    </main>
  );
}
