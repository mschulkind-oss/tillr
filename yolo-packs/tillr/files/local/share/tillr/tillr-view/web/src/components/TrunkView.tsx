import { useScreenRoute } from "../models/route";
import { useQuery } from "@tanstack/react-query";
import { fetchDisabledTests, fetchLanding, fetchLandings } from "../models/api";
import type { DisabledTestEntry, HostedCiTarget, ItemView, LandingRow, SnapshotData } from "../models/types";
import { FALLBACK_POLL_MS, queryKeys, useControlRoomQuery } from "../models/queries";
import { RefusalState, refusalCode } from "./RefusalState";
import { formatCategoryBadge, formatDurationMS } from "../models/controlRoomFormat";

export function useTrunkRoute() {
  const route = useScreenRoute();
  return route === "/trunk" || route.startsWith("/trunk?") || route.startsWith("/landing/") ? route : null;
}

const itemLink = (item: string) => `/item/${encodeURIComponent(item)}`;
const runLink = (_item: string, run: string) => `/run/${encodeURIComponent(run)}`;

function LandingFacts({ row }: { row: LandingRow }) {
  return <>
    <p>{row.result}{row.reason ? ` — ${row.reason}` : ""}</p>
    <p>{row.at_ms === null ? "Clock unrecorded" : new Date(row.at_ms).toISOString()} · {row.epistemic_state}</p>
    {row.trunk_before || row.trunk_after ? <p><code>{row.trunk_before}</code> → <code>{row.trunk_after}</code></p> : null}
    <div className="trunk__links">
      {row.parent_id ? <a href={itemLink(row.parent_id)}>Parent {row.parent_title || row.parent_id}{row.part_label ? ` · part ${row.part_label}` : ""}</a> : null}
      {row.item_id ? <a href={itemLink(row.item_id)}>Item {row.item_id}</a> : null}
      {row.run_id && row.item_id ? <a href={runLink(row.item_id, row.run_id)}>Run {row.run_id}</a> : null}
      {row.pass_id ? <a href={`/pass/${encodeURIComponent(row.pass_id)}`}>Pass {row.pass_id}</a> : <span>Pass unrecorded</span>}
      {row.fix_run_id && row.item_id ? <a href={runLink(row.item_id, row.fix_run_id)}>Fix run {row.fix_run_id}</a> : null}
      {row.fixer_item ? <a href={itemLink(row.fixer_item)}>Fixer item {row.fixer_item}</a> : null}
      {row.red_sha ? <a href={`/trunk?sha=${encodeURIComponent(row.red_sha)}`}>Red commit {row.red_sha}</a> : null}
    </div>
    {row.conflict_paths?.length ? <p>Conflicts: {row.conflict_paths.join(", ")}</p> : null}
    {row.failing_checks?.length ? <p>Failing checks: {row.failing_checks.join(", ")}</p> : null}
    {row.gated_tree || row.landed_tree ? <p>Gated tree: <code>{row.gated_tree || "unrecorded"}</code><br />Landed tree: <code>{row.landed_tree || "unrecorded"}</code>{row.gated_tree && row.landed_tree ? ` · ${row.gated_tree === row.landed_tree ? "same tree" : "different trees"}` : ""}</p> : null}
    {row.gate_skipped_reason ? <p>Gate skipped: {row.gate_skipped_reason}</p> : null}
  </>;
}

function landingOutcome(row: LandingRow): { label: string; symbol: string; tone: "green" | "red" | "amber" | "neutral" } {
  if (row.kind === "revert") return { label: "Reverted (post-landing check failed)", symbol: "✕", tone: "red" };
  if (row.kind === "acquittal") return { label: "Skipped while trunk was red", symbol: "⏸", tone: "amber" };
  if (row.result === "squash-conflict") return { label: "Squash conflict", symbol: "✕", tone: "red" };
  if (row.result === "landed") return { label: "Landed cleanly", symbol: "✓", tone: "green" };
  return { label: row.result || "Recorded", symbol: "·", tone: "neutral" };
}

function ciChipInfo(ci: HostedCiTarget): { text: string; symbol: string; tone: "green" | "red" | "amber" } | null {
  if (!ci.conclusion && !ci.workflow) return null;
  const wf = ci.workflow || ci.target || "CI";
  const c = (ci.conclusion || "").toLowerCase();
  if (c === "success" || c === "passing" || c === "passed") {
    return { text: `CI: passing (${wf})`, symbol: "✓", tone: "green" };
  }
  if (c === "failure" || c === "failing" || c === "failed" || c === "error" || c === "timed_out") {
    return { text: `CI: failing (${wf})`, symbol: "✕", tone: "red" };
  }
  return { text: `CI: ${ci.conclusion || "pending"} (${wf})`, symbol: "◷", tone: "amber" };
}

export function TrunkView({ route, paused, live, snapshot }: { route: string; paused: boolean; live: boolean; snapshot?: SnapshotData }) {
  const id = route.startsWith("/landing/") ? decodeURIComponent(route.slice("/landing/".length)) : null;
  const commit = id === null ? new URLSearchParams(route.split("?")[1] ?? "").get("sha") : null;
  const history = useQuery({ queryKey: queryKeys.landings(), queryFn: ({ signal }) => fetchLandings(signal), enabled: id === null, refetchInterval: paused || live ? false : FALLBACK_POLL_MS, retry: false, refetchOnWindowFocus: false });
  const detail = useQuery({ queryKey: queryKeys.landing(id ?? ""), queryFn: ({ signal }) => fetchLanding(id as string, signal), enabled: id !== null, refetchInterval: paused || live ? false : FALLBACK_POLL_MS, retry: false, refetchOnWindowFocus: false });
  const disabledQuery = useQuery({ queryKey: queryKeys.disabledTests(), queryFn: ({ signal }) => fetchDisabledTests(signal), enabled: id === null && !commit, refetchInterval: paused || live ? false : FALLBACK_POLL_MS, retry: false, refetchOnWindowFocus: false });
  const controlRoom = useControlRoomQuery(live, paused, id === null && !commit);
  const query = id === null ? history : detail;
  const rows = history.data?.data.rows ?? [];
  const disabledEntries: DisabledTestEntry[] = disabledQuery.data?.data.entries ?? [];
  const shown = commit ? rows.filter(row => row.red_sha === commit || row.trunk_before === commit || row.trunk_after === commit) : rows;

  const itemsById = new Map<string, ItemView>();
  for (const item of snapshot?.items ?? []) itemsById.set(item.item_id, item);

  const trunk = controlRoom.data?.data.trunk;
  const hostedCI = controlRoom.data?.data.hosted_ci ?? [];
  const push = snapshot?.push;
  const pushTarget = `${push?.remote || "origin"}/${push?.ref || "main"}`;
  const pushLagText = push
    ? push.unpublished_main_count != null
      ? push.unpublished_main_count === 0
        ? `Up to date with ${pushTarget}`
        : `${push.unpublished_main_count} unpushed to ${pushTarget}`
      : push.what || `Push status: ${pushTarget}`
    : "Push lag unrecorded";

  const trunkState = trunk?.state ?? "unknown";
  const trunkBadge = trunkState === "green"
    ? { symbol: "✓", label: "Local trunk green", tone: "green" }
    : trunkState === "red"
      ? { symbol: "✕", label: "Local trunk red", tone: "red" }
      : { symbol: "◷", label: "Local trunk unproved", tone: "amber" };

  const elapsedStr = formatDurationMS(trunk?.heavy_proof_elapsed_ms);
  const medianStr = formatDurationMS(trunk?.heavy_proof_median_ms);

  return <main className="trunk" aria-label={id ? "Landing detail" : "Trunk & Releases"}>
    <div className="trunk__head">
      {id ? <h2>Landing {id}</h2> : commit ? <h2>Trunk commit {commit}</h2> : <h1>Trunk &amp; Releases</h1>}
      <a href="/">Back to Pulse</a>
      {id || commit ? <a href="/trunk">All landings</a> : null}
      <button className="btn" type="button" onClick={() => { void query.refetch(); if (id === null && !commit) { void disabledQuery.refetch(); void controlRoom.refetch(); } }}>Refresh</button>
    </div>

    {id === null && !commit ? <section className="trunk-banner" aria-label="Trunk and Proof Banner">
      <div className="trunk-banner__top">
        <span className={`trunk-pill trunk-pill--${trunkBadge.tone}`} data-tone={trunkBadge.tone}>
          <span aria-hidden="true">{trunkBadge.symbol}</span> {trunkBadge.label}
          {trunkState === "red" && trunk?.red_sha ? <> · <code>{trunk.red_sha.slice(0, 8)}</code></> : null}
        </span>
        <span className="trunk-banner__push">{pushLagText}</span>
        {hostedCI.map((ci, idx) => {
          const chip = ciChipInfo(ci);
          if (!chip) return null;
          return <span key={`${ci.target}-${idx}`} className={`trunk-ci-chip trunk-ci-chip--${chip.tone}`} data-tone={chip.tone}>
            <span aria-hidden="true">{chip.symbol}</span> {chip.text}
          </span>;
        })}
      </div>
      <div className="trunk-banner__details">
        {trunk?.heavy_proof_sha ? <p>
          <strong>Heavy proof:</strong> <code>{trunk.heavy_proof_sha.slice(0, 8)}</code>
          {elapsedStr ? <> · {elapsedStr} elapsed</> : null}
          {medianStr ? <> (median {medianStr})</> : null}
        </p> : null}
        {trunk?.failing_checks?.length ? <p className="trunk-banner__failing">
          <strong>Failing tests:</strong> {trunk.failing_checks.join(", ")}
        </p> : null}
        {trunk?.active_fixer_item_id ? <p>
          <strong>Active trunk fixer:</strong>{" "}
          <a href={itemLink(trunk.active_fixer_item_id)}>{trunk.active_fixer_title || trunk.active_fixer_item_id}</a>
          {trunk.active_fixer_run_id ? <> · <a href={runLink(trunk.active_fixer_item_id, trunk.active_fixer_run_id)}>Run {trunk.active_fixer_run_id}</a></> : null}
        </p> : null}
      </div>
    </section> : null}

    {query.error ? <RefusalState code={refusalCode(query.error)} message={query.error.message} sentences={{}} onRetry={() => void query.refetch()} /> : query.isPending ? <p role="status">Reading landings…</p> : id ? <LandingFacts row={detail.data!.data} /> : <>
      {!commit ? <section className="trunk__disabled" aria-label="Disabled tests">
        <h3>Disabled tests ({disabledEntries.length})</h3>
        {disabledQuery.error ? <p role="status">Could not read disabled tests: {disabledQuery.error.message}</p> : disabledEntries.length === 0 ? <p>No disabled tests.</p> : <ul className="trunk__disabled-list">{disabledEntries.map(entry => <li key={entry.selector}>
          <code>{entry.selector}</code> · {entry.source}
          {entry.failed_on ? <> · failed on <code>{entry.failed_on}</code></> : null}
          {entry.listed_at ? <> · listed {entry.listed_at}</> : <> · age unrecorded</>}
          {" · "}
          {entry.covering_item ? <a href={itemLink(entry.covering_item)}>{entry.covering_item}</a> : <span>uncovered</span>}
          {entry.first_line ? <p><code>{entry.first_line}</code></p> : null}
        </li>)}</ul>}
      </section> : null}
      <p className="muted">Newest first. Times come from recorded events.</p>
      {commit ? <p>Recorded relationships for this commit. To inspect its Git contents: <code>git show {commit}</code></p> : null}
      {shown.length === 0 ? <p>{commit ? "No recorded relationships for this commit." : "No landings recorded."}</p> : null}
      <ol className="trunk__rows" aria-label="Landing Stream">{[...shown].reverse().map((row, index) => {
        if (row.kind === "gap") {
          return <li className="trunk__row trunk__row--gap" key={`gap-${row.event_seq}-${index}`}>
            <p>Unrecorded trunk move: <code>{row.trunk_before}</code> → <code>{row.trunk_after}</code> · time unrecorded</p>
          </li>;
        }
        const snapItem = row.item_id ? itemsById.get(row.item_id) : undefined;
        const title = row.item_title || snapItem?.title || (row.kind === "acquittal" ? "Skipped while trunk was red" : row.kind === "revert" ? "Automatic revert" : row.landing_id || "Landing");
        const category = formatCategoryBadge(row.category || snapItem?.category);
        const outcome = landingOutcome(row);
        return <li className={`trunk__row trunk__row--${row.kind}`} key={row.landing_id ?? `${row.kind}-${row.event_seq}-${index}`}>
          <div className="trunk-stream-row__head">
            <h3>
              {row.item_id ? <a href={itemLink(row.item_id)}>{title}</a> : title}
            </h3>
            {category ? <span className={`category-badge category-badge--${category.toLowerCase()}`}>{category}</span> : null}
            <span className={`trunk-outcome trunk-outcome--${outcome.tone}`} data-tone={outcome.tone}>
              <span aria-hidden="true">{outcome.symbol}</span> {outcome.label}
            </span>
          </div>
          <p className="muted">
            {row.at_ms === null ? "Time unrecorded" : new Date(row.at_ms).toLocaleString()}
            {row.item_id && (row.item_title || snapItem?.title) ? <> · <code>{row.item_id}</code></> : null}
            {row.trunk_after ? <> · <code>{row.trunk_after.slice(0, 8)}</code></> : null}
          </p>
          {row.failing_checks?.length ? <p>Failing checks: {row.failing_checks.join(", ")}</p> : null}
          {row.conflict_paths?.length ? <p>Conflicts: {row.conflict_paths.join(", ")}</p> : null}
          <div className="trunk__links">
            {row.parent_id ? <a href={itemLink(row.parent_id)}>Parent {row.parent_title || row.parent_id}{row.part_label ? ` · part ${row.part_label}` : ""}</a> : null}
            {row.landing_id ? <a href={`/landing/${encodeURIComponent(row.landing_id)}`}>{row.landing_id}</a> : null}
            {row.run_id && row.item_id ? <a href={runLink(row.item_id, row.run_id)}>Run {row.run_id}</a> : null}
            {row.fix_run_id && row.item_id ? <a href={runLink(row.item_id, row.fix_run_id)}>Fix run {row.fix_run_id}</a> : null}
            {row.fixer_item ? <a href={itemLink(row.fixer_item)}>Fixer item {row.fixer_item}</a> : null}
            {row.red_sha ? <a href={`/trunk?sha=${encodeURIComponent(row.red_sha)}`}>Red commit {row.red_sha}</a> : null}
          </div>
        </li>;
      })}</ol>
    </>}
  </main>;
}
