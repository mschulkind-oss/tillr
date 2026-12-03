import { RowQuestions } from "./DesignRollup";
import { formatFinishedByState, localTime } from "../models/board";
import { formatSnapshotLaneSummary } from "../models/lanes";
import { RunningWork, formatRunningWorkSummaryLine } from "./RunningWork";
import { loopAlive } from "../models/loop";
import type { LifeListRow, AlertsData, DrainSummary, LaneRow, NoOrderedWorkStatus, PassRow, RunningWorkPayload, SnapshotData, WaitingRow, WhySource } from "../models/types";
import { HomeAlertsPanel, isAlertsPromoted } from "./AlertsPage";
import { SettledDecisionConflictCard } from "./ItemDetailPane";
import { DesignsWaiting, NoOrderedWorkBanner, WhySourceLine } from "./WhyPass";
import { ClassState, EntityLink, type EntityKind } from "./EntityLink";
import { waitingActors, waitingIdentity, waitingOrder } from "../models/waiting";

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
  const stop = alive ? null : drain?.stop;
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

function LifeList({ title, rows, empty }: { title: string; rows: LifeListRow[]; empty: string }) {
  return <section aria-label={title} className="life-list">
    <h2>{title} · {rows.length}</h2>
    {rows.length === 0 ? <p>{empty}</p> : <ul>{rows.map(row => <li key={row.item_id}>
      <EntityLink kind="item" id={row.item_id} /> {row.title} · {row.state} · {row.spend_recorded ? "spend recorded" : "spend not recorded"} · {row.nodes} node{row.nodes === 1 ? "" : "s"}
      {row.open_questions.length ? <> · asks: {row.open_questions.join(", ")}</> : null}
    </li>)}</ul>}
  </section>;
}

const CLASSES = ["alarm", "needs you", "needs a cause", "waits on work", "waits on the loop", "ready", "moving"];
export function Home({ vantageBaseUrl = "", writesEnabled = false, onQuestionsChanged, snapshot, waiting, waitingError, passes, passesError, runningWork, runningWorkError, now, whySource, designsWaiting, noOrderedWork, alerts, alertsError }: {
  whySource?: WhySource; designsWaiting?: WaitingRow[]; noOrderedWork?: NoOrderedWorkStatus; vantageBaseUrl?: string; writesEnabled?: boolean; onQuestionsChanged?: () => void;
  lanes?: LaneRow[]; lanesError?: Error | null;
  runningWork?: RunningWorkPayload; runningWorkError?: Error | null; now?: number;
  snapshot?: SnapshotData; waiting?: WaitingRow[]; waitingError?: Error | null;
  passes?: PassRow[]; passesError?: Error | null;
  alerts?: AlertsData; alertsError?: Error | null;
}) {
  const rows = waiting ?? [];
  const actors = waitingActors(rows);
  const classes = [...CLASSES, ...new Set(rows.map(row => row.class).filter(value => !CLASSES.includes(value)))];
  const notMoving = rows.filter(row => !["ready", "moving"].includes(row.class)).length;
  const promotedAlerts = isAlertsPromoted(alerts);
  return <main className="home">
    <h1>Home</h1>
    {promotedAlerts ? <HomeAlertsPanel data={alerts} error={alertsError} promoted={true} /> : null}
    {snapshot?.needs_you || snapshot?.draining ? <div className="home__life">
      <LifeList title="Needs you" rows={snapshot.needs_you ?? []} empty="No open owner question." />
      <LifeList title="Draining" rows={snapshot.draining ?? []} empty="Nothing is draining." />
    </div> : null}
    <div className="home__columns">
      <div>
        {/* The list is the planner's answer, so a planner that cannot be asked leaves the LIST
            unknown — never the drain "not moving". The loop's own state is the heartbeat in
            the header and the loop summary, and it does not depend on the planner. */}
        <h2>Not moving · {waiting ? `${notMoving} of ${rows.length} unlanded` : waitingError ? "unknown: the planner could not be asked" : "not yet read"} <a href="/items">all → Items</a></h2>
        {waiting ? <WhySourceLine source={whySource} /> : null}
        {waiting ? <NoOrderedWorkBanner status={noOrderedWork} baseUrl={vantageBaseUrl} /> : null}
        {waiting ? <p aria-label="Waiting summary">Owner-waiting {actors.owner} · next: drain {actors.drain} · design seat {actors.design}</p> : null}
        {waitingError ? <p role="alert">The planner could not be asked, so which items are waiting is unknown (the loop's own state is in the header, and does not depend on it): {waitingError.message}</p> : waiting === undefined ? <p role="status">Reading waiting rows…</p> : rows.length === 0 ? <p>No unlanded items in the waiting answer.</p> : classes.map(value => {
          const group = rows.filter(row => row.class === value).sort(waitingOrder);
          if (!group.length) return null;
          return <section key={value} data-class={value}>
            <h2><ClassState value={value} /> · {group.length}</h2>
            <table><thead><tr><th>#</th><th>Item</th><th>Class</th><th>Where</th><th>Why</th><th>Since</th></tr></thead>
              <tbody>{group.slice(0, 8).map(row => <tr key={waitingIdentity(row)}>
                <td>{row.place ?? "—"}</td>
                <td>{row.observation || row.document || <><EntityLink kind="item" id={row.item_id} state={row.class} />{row.split_part ? <> ({row.split_part.parent_title ? `${row.split_part.parent_title} · ` : ""}part {row.split_part.part_label})</> : null}</>}
                  <div className="home__mover">mover: <EntityText value={row.mover} snapshot={snapshot} rows={rows} passes={passes} /></div></td>
                <td><ClassState value={row.class} /></td><td>{row.where}</td><td>{row.why}{row.cited_decisions?.length ? <SettledDecisionConflictCard itemId={row.item_id} filedBy={row.filed_by} requestWords={row.request_words} mover={row.mover.split(";")[0]?.trim()} citedDecisions={row.cited_decisions} runId={row.conflict_run_id} evidence={row.conflict_evidence} /> : null}{row.graph_changes?.map((change, index) => <p key={index}>{change}</p>)}<RowQuestions row={row} baseUrl={vantageBaseUrl} writesEnabled={writesEnabled} onChanged={onQuestionsChanged} /></td><td>{row.since}{row.waited ? ` · waited ${row.waited}` : ""}</td>
              </tr>)}</tbody></table>
            {group.length > 8 ? <a href={`/items?class=${encodeURIComponent(value)}`}>{group.length - 8} more {value}</a> : null}
          </section>;
        })}
        <DesignsWaiting designs={designsWaiting} />
      </div>
      <aside>
        {!promotedAlerts ? <HomeAlertsPanel data={alerts} error={alertsError} promoted={false} /> : null}
        <RunningWork data={runningWork} summaryFallback={snapshot?.running_work} error={runningWorkError} now={now} />
        <h2>Last passes</h2>
        {passesError ? <p role="alert">Passes refused: {passesError.message}</p> : passes ? passes.length ? <ul>{newestPasses(passes).slice(0, 3).map(pass => <li key={pass.dispatched_at_ms}>
          <EntityLink kind="pass" id={passStamp(pass.dispatched_at_ms)} /> · {passCounts(pass)}
        </li>)}</ul> : <p>No pass recorded.</p> : <p>Reading passes…</p>}
      </aside>
    </div>
  </main>;
}
