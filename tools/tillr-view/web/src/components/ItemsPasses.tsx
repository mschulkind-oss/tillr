import { RowQuestions } from "./DesignRollup";
import { useEffect, useMemo, useRef, useState } from "react";
import type {
  LandingRow, ItemView, LandedVelocitySeries, MilestoneBurndownSeries, NoOrderedWorkStatus, ParallelHeatmapCell, ParallelHeatmapSeries, PassRow, QueueFrontSummary, SnapshotData, WaitingRow, WhySource } from "../models/types";
import { DesignsWaiting, NoOrderedWorkBanner, WhySourceLine } from "./WhyPass";
import { waitingIdentity, waitingOrder } from "../models/waiting";
import { EntityLink } from "./EntityLink";
import { EntityText, newestPasses, passCounts, passStamp } from "./Home";
import { currentRoute, navigate, useScreenRoute } from "../models/route";
import { placeItem, type ItemPlacement } from "../models/api";
import { formatCategoryBadge, milestoneBucket, plainItemState, plainSkipReason } from "../models/controlRoomFormat";

function useListParams() {
  const route = useScreenRoute();
  const [routePath, query = ""] = route.split("?");
  const params = new URLSearchParams(query);
  const set = (key: string, value: string) => {
    const next = new URLSearchParams(window.location.search);
    if (value) next.set(key, value); else next.delete(key);
    navigate(`${window.location.pathname}${next.size ? `?${next}` : ""}`, { replace: true });
  };
  return { routePath, params, set };
}

/** Keep membership and order still while reading. Existing rows may update their facts;
 * arrivals and removals wait until the reader explicitly accepts the new list. */
function useStableList<T>(incoming: T[], identity: (row: T) => string, scope: string) {
  const [held, setHeld] = useState(false);
  const [accepted, setAccepted] = useState<{ scope: string; ids: string[] }>({ scope, ids: [] });
  const [focused, setFocused] = useState<string | null>(null);
  const listRef = useRef<HTMLElement>(null);
  const ids = incoming.map(identity);
  const sameScope = accepted.scope === scope;
  const pinned = held && sameScope;
  const visibleIDs = pinned ? accepted.ids : ids;
  const retained = useRef(new Map<string, T>());
  for (const row of incoming) retained.current.set(identity(row), row);
  const visible = visibleIDs.map(id => retained.current.get(id)).filter((row): row is T => row !== undefined);
  const newer = pinned ? ids.filter(id => !accepted.ids.includes(id)).length : 0;
  const removed = pinned ? accepted.ids.filter(id => !ids.includes(id)).length : 0;
  const updates = newer + removed;
  // Ignore the old server order during our own optimistic move, but not a later
  // order from another writer. Compare common rows so arrivals stay 'newer'.
  const localBase = useRef<string | null>(null);
  const signature = ids.join("\n");
  const common = new Set(ids.filter(id => accepted.ids.includes(id)));
  const orderChanged = pinned && localBase.current !== signature &&
    ids.filter(id => common.has(id)).join("\n") !== accepted.ids.filter(id => common.has(id)).join("\n");
  useEffect(() => {
    if (localBase.current !== signature) localBase.current = null;
  }, [signature]);
  const setOrder = (next: string[], optimistic = false) => {
    localBase.current = optimistic ? signature : null;
    setAccepted({ scope, ids: next });
    setHeld(true);
  };
  useEffect(() => {
    if (!pinned) setAccepted({ scope, ids });
    if (!sameScope) { setHeld(false); setFocused(null); }
  }, [scope, ids.join("\n"), pinned, sameScope]);
  useEffect(() => {
    const onScroll = () => {
      const shell = listRef.current?.closest(".observatory-shell");
      if (window.scrollY > 0 || (shell?.scrollTop ?? 0) > 0 || (listRef.current?.scrollTop ?? 0) > 0) setHeld(true);
    };
    window.addEventListener("scroll", onScroll, true);
    return () => window.removeEventListener("scroll", onScroll, true);
  }, []);
  useEffect(() => {
    const row = [...(listRef.current?.querySelectorAll<HTMLElement>("[data-row-id]") ?? [])].find(row => row.dataset.rowId === focused);
    row?.focus({ preventScroll: true });
    row?.scrollIntoView?.({ block: "nearest" });
  }, [focused]);
  const focus = (id: string) => { setHeld(true); setFocused(id); };
  const accept = () => {
    localBase.current = null;
    setAccepted({ scope, ids });
    setHeld(false);
    setFocused(null);
    if (listRef.current) listRef.current.scrollTop = 0;
    const shell = listRef.current?.closest(".observatory-shell");
    if (shell) shell.scrollTop = 0;
    // jsdom does not implement scrollTo; a real browser does.
    if (window.scrollY > 0) window.scrollTo(0, 0);
  };
  const refreshed = () => { localBase.current = null; };
  return { visible, newer, updates, orderChanged, setOrder, refreshed, focused, focus, accept, listRef };
}

function useRowKeys(ids: string[], focused: string | null, focus: (id: string) => void, href: (id: string) => string, move?: (id: string, delta: number) => void) {
  useEffect(() => {
    const key = (event: KeyboardEvent) => {
      const target = event.target;
      if (event.metaKey || event.ctrlKey || event.altKey || (target instanceof HTMLElement &&
        (target.matches("input, textarea, select, summary") || target.isContentEditable))) return;
      if (move && focused && ["J", "K"].includes(event.key)) {
        event.preventDefault(); move(focused, event.key === "J" ? 1 : -1); return;
      }
      if (target instanceof HTMLElement && target.matches("button")) return;
      if (event.key === "u") { event.preventDefault(); navigate("/"); return; }
      if (!["j", "k", "Enter", "[", "]"].includes(event.key) || !ids.length) return;
      event.preventDefault();
      const at = ids.indexOf(focused ?? "");
      const delta = ["j", "]"].includes(event.key) ? 1 : -1;
      const next = event.key === "Enter" ? Math.max(0, at) : at < 0 ? 0 : Math.max(0, Math.min(ids.length - 1, at + delta));
      const id = ids[next];
      focus(id);
      if (["Enter", "[", "]"].includes(event.key)) navigate(href(id));
    };
    window.addEventListener("keydown", key);
    return () => window.removeEventListener("keydown", key);
  }, [ids.join("\n"), focused, focus, href, move]);
}

type QueueTab = "active" | "owner-blocked" | "blocked" | "landed";
const MS_24H = 86_400_000;
const OPERATIONAL_MILESTONES = new Set(["Fixers", "Requests", "Unmilestoned"]);

interface MilestoneSummary {
  milestone: string;
  queued: number;
  running: number;
  blocked: number;
  landed24h: number;
}

function isOwnerBlockedRow(row: WaitingRow): boolean {
  return row.class === "needs you" ||
    (row.question_refs?.length ?? 0) > 0 ||
    (row.question_holds?.length ?? 0) > 0 ||
    row.why === "question-open" ||
    row.why === "owner-only-owed" ||
    row.mover.startsWith("owner");
}

function isBlockedOrStuckRow(row: WaitingRow): boolean {
  return ["needs you", "waits on work", "alarm", "needs a cause"].includes(row.class);
}

const BURNDOWN_WINDOWS = ["24h", "48h", "7d"] as const;

function polylinePath(values: number[], width: number, height: number, padX: number, padY: number, maxVal: number): string {
  if (values.length === 0) return "";
  const plotW = Math.max(1, width - padX * 2);
  const plotH = Math.max(1, height - padY * 2);
  const scaleMax = Math.max(1, maxVal);
  return values.map((val, idx) => {
    const x = values.length === 1 ? padX + plotW / 2 : padX + (idx / (values.length - 1)) * plotW;
    const y = padY + plotH - (val / scaleMax) * plotH;
    return `${idx === 0 ? "M" : "L"}${x.toFixed(1)},${y.toFixed(1)}`;
  }).join(" ");
}

function MilestoneBurndownChart({
  burndown,
  selectedMilestone,
  onSelectMilestone,
}: {
  burndown?: Record<string, MilestoneBurndownSeries>;
  selectedMilestone: string;
  onSelectMilestone: (milestone: string) => void;
}) {
  const [windowKey, setWindowKey] = useState<(typeof BURNDOWN_WINDOWS)[number]>("24h");
  if (!burndown) return null;
  const available = BURNDOWN_WINDOWS.filter(w => burndown[w] !== undefined);
  if (available.length === 0) return null;
  const activeWindow = burndown[windowKey] ? windowKey : available[0];
  const series = burndown[activeWindow];
  if (!series || series.milestones.length === 0) return null;

  const visibleMilestones = selectedMilestone && series.milestones.some(m => m.milestone === selectedMilestone)
    ? series.milestones.filter(m => m.milestone === selectedMilestone)
    : series.milestones;

  const svgW = 280;
  const svgH = 88;
  const padX = 8;
  const padY = 8;

  return <section className="queue-burndown" aria-label="Milestone Burndown Chart">
    <div className="queue-burndown__head">
      <div className="queue-burndown__title-row">
        <h2>Milestone Burndown{series.partial ? <span className="muted" title="Partial history in window"> ~</span> : null}</h2>
        <div className="queue-burndown__legend" aria-label="Burndown legend">
          <span className="queue-burndown__legend-item queue-burndown__legend-item--remaining">Remaining</span>
          <span className="queue-burndown__legend-item queue-burndown__legend-item--completed">Completed</span>
          <span className="queue-burndown__legend-item queue-burndown__legend-item--idle">Idle gap</span>
        </div>
      </div>
      <div className="queue-burndown__windows" role="group" aria-label="Burndown window">
        {available.map(w => (
          <button
            key={w}
            type="button"
            className={`queue-burndown__window${activeWindow === w ? " queue-burndown__window--active" : ""}`}
            aria-pressed={activeWindow === w}
            onClick={() => setWindowKey(w)}
          >
            {w}
          </button>
        ))}
      </div>
    </div>
    <div className="queue-burndown__grid">
      {visibleMilestones.map(ms => {
        const buckets = ms.buckets;
        const latest = buckets[buckets.length - 1];
        const maxVal = Math.max(1, ...buckets.map(b => Math.max(b.remaining, b.completed)));
        const remPath = polylinePath(buckets.map(b => b.remaining), svgW, svgH, padX, padY, maxVal);
        const compPath = polylinePath(buckets.map(b => b.completed), svgW, svgH, padX, padY, maxVal);
        let idleCount = 0;
        const idleRects: { x: number; w: number }[] = [];
        const plotW = svgW - padX * 2;
        const stepW = buckets.length > 1 ? plotW / (buckets.length - 1) : plotW;
        for (let i = 1; i < buckets.length; i++) {
          const prev = buckets[i - 1];
          const cur = buckets[i];
          if (cur.remaining === prev.remaining && cur.completed === prev.completed) {
            idleCount++;
            const x = padX + ((i - 1) / (buckets.length - 1)) * plotW;
            idleRects.push({ x, w: Math.max(1, stepW) });
          }
        }
        const activeCount = Math.max(0, buckets.length - 1 - idleCount);
        const isSelected = selectedMilestone === ms.milestone;
        return <article key={ms.milestone} className={`queue-burndown__card${isSelected ? " queue-burndown__card--active" : ""}`}>
          <div className="queue-burndown__card-head">
            <button type="button" className="queue-burndown__milestone-btn" onClick={() => onSelectMilestone(ms.milestone)}>
              <strong>{ms.milestone}</strong>
            </button>
            <span className="queue-burndown__stats muted">
              {latest ? `${latest.remaining} remaining · ${latest.completed} completed` : "0 remaining · 0 completed"}
            </span>
          </div>
          <svg
            className="queue-burndown__svg"
            viewBox={`0 0 ${svgW} ${svgH}`}
            role="img"
            aria-label={`${ms.milestone} burndown chart (${activeWindow})`}
          >
            <title>{`${ms.milestone} burndown: ${latest?.remaining ?? 0} remaining, ${latest?.completed ?? 0} completed`}</title>
            {idleRects.map((rect, idx) => (
              <rect key={idx} className="queue-burndown__idle" x={rect.x.toFixed(1)} y={padY} width={rect.w.toFixed(1)} height={svgH - padY * 2} />
            ))}
            <line className="queue-burndown__axis" x1={padX} y1={svgH - padY} x2={svgW - padX} y2={svgH - padY} />
            {remPath ? <path className="queue-burndown__line queue-burndown__line--remaining" data-series="remaining" d={remPath} fill="none" /> : null}
            {compPath ? <path className="queue-burndown__line queue-burndown__line--completed" data-series="completed" d={compPath} fill="none" /> : null}
          </svg>
          <div className="queue-burndown__card-foot muted">
            <span>{activeWindow} ago → now</span>
            <span>{activeCount}h active · {idleCount}h idle</span>
          </div>
        </article>;
      })}
    </div>
  </section>;
}

const HEATMAP_WINDOWS = ["24h", "48h", "7d"] as const;

function formatHeatmapBucketLabel(startMS: number, windowLabel: string): string {
  const iso = new Date(startMS).toISOString();
  if (windowLabel === "7d") {
    return `${iso.slice(5, 10)} ${iso.slice(11, 16)}`;
  }
  return iso.slice(11, 16);
}

function heatmapLevel(cell: ParallelHeatmapCell, series: ParallelHeatmapSeries): 0 | 1 | 2 | 3 | 4 {
  if (cell.run_count <= 0) return 0;
  if (series.max_intensity <= 0) {
    return cell.peak_concurrent > 1 ? 3 : 1;
  }
  const ratio = cell.intensity > 0 ? cell.intensity / series.max_intensity : 0.15;
  if (ratio >= 0.75) return 4;
  if (ratio >= 0.5) return 3;
  if (ratio >= 0.25) return 2;
  return 1;
}

function ParallelActivityHeatmap({
  parallelHeatmap,
  milestoneFilter,
  onSelectMilestone,
}: {
  parallelHeatmap?: Record<string, ParallelHeatmapSeries>;
  milestoneFilter: string;
  onSelectMilestone: (milestone: string) => void;
}) {
  const [windowKey, setWindowKey] = useState<(typeof HEATMAP_WINDOWS)[number]>("24h");
  if (!parallelHeatmap) return null;
  const series = parallelHeatmap[windowKey] ?? parallelHeatmap["24h"] ?? Object.values(parallelHeatmap)[0];
  if (!series) return null;

  return <section className="queue-heatmap" aria-label="Parallel Activity Heatmap">
    <div className="queue-heatmap__head">
      <div>
        <h2 className="queue-heatmap__title">Parallel Activity Heatmap</h2>
        <p className="queue-heatmap__meta muted">
          {series.sample_size} runs · {series.concurrent_buckets} concurrent windows · Peak {series.max_peak_concurrent} active
          {series.partial ? <> · <span className="partial-chip" title="Store history does not cover the full window">~ Partial history</span></> : null}
        </p>
      </div>
      <div className="queue-heatmap__windows" role="group" aria-label="Heatmap window">
        {HEATMAP_WINDOWS.map(w => (
          <button
            key={w}
            type="button"
            className={`btn${windowKey === w ? " queue-heatmap__window--active" : ""}`}
            aria-pressed={windowKey === w}
            onClick={() => setWindowKey(w)}
          >
            {w}
          </button>
        ))}
      </div>
    </div>
    {series.rows.length === 0 ? (
      <p className="muted">No execution activity recorded in this window.</p>
    ) : (
      <div className="queue-heatmap__scroll">
        <table className="queue-heatmap__grid" aria-label="Parallel activity by milestone and time">
          <thead>
            <tr>
              <th scope="col">Milestone</th>
              {series.buckets.map((bucket, idx) => {
                const label = formatHeatmapBucketLabel(bucket.start_ms, series.window);
                const showTick = idx % 4 === 0 || idx === series.buckets.length - 1;
                return (
                  <th
                    key={bucket.start_ms}
                    scope="col"
                    className={bucket.active_milestones > 1 ? "queue-heatmap__col--parallel" : undefined}
                    title={`${label} UTC · ${bucket.active_milestones} active milestones`}
                  >
                    {showTick ? label : ""}
                  </th>
                );
              })}
            </tr>
          </thead>
          <tbody>
            {series.rows.map(row => {
              const active = milestoneFilter === row.milestone;
              return (
                <tr key={row.milestone}>
                  <th scope="row">
                    <button
                      type="button"
                      className={`queue-heatmap__milestone${active ? " queue-heatmap__milestone--active" : ""}`}
                      aria-pressed={active}
                      onClick={() => onSelectMilestone(active ? "" : row.milestone)}
                    >
                      {row.milestone}
                    </button>
                  </th>
                  {row.cells.map((cell, idx) => {
                    const bucket = series.buckets[idx];
                    const level = heatmapLevel(cell, series);
                    const timeLabel = bucket ? formatHeatmapBucketLabel(bucket.start_ms, series.window) : "";
                    const cellLabel = `${row.milestone} at ${timeLabel} UTC: ${cell.run_count} runs, peak ${cell.peak_concurrent} active, ${cell.intensity.toFixed(2)} avg lanes`;
                    const isParallel = (bucket?.active_milestones ?? 0) > 1 && cell.run_count > 0;
                    return (
                      <td
                        key={bucket?.start_ms ?? idx}
                        className={`heatmap-cell heatmap-cell--level-${level}${isParallel ? " heatmap-cell--parallel" : ""}`}
                        data-level={level}
                        title={cellLabel}
                        aria-label={cellLabel}
                      >
                        {cell.run_count > 0 ? cell.peak_concurrent : "·"}
                      </td>
                    );
                  })}
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    )}
  </section>;
}

const VELOCITY_WINDOWS = ["2h", "6h", "24h"] as const;

function QueueFrontAndVelocity({
  queueFront,
  landedVelocity,
  milestoneFilter,
  onSelectMilestone,
}: {
  queueFront?: QueueFrontSummary;
  landedVelocity?: Record<string, LandedVelocitySeries>;
  milestoneFilter: string;
  onSelectMilestone: (milestone: string) => void;
}) {
  const [windowKey, setWindowKey] = useState<(typeof VELOCITY_WINDOWS)[number]>("24h");
  if (!queueFront && !landedVelocity) return null;
  const velocitySeries = landedVelocity ? (landedVelocity[windowKey] ?? landedVelocity["24h"] ?? Object.values(landedVelocity)[0]) : undefined;

  return <section className="queue-front-velocity" aria-label="Top-25 Queue Front and Landed Velocity">
    {queueFront ? <div className="queue-front-panel" aria-label="Top-25 Queue Front by Milestone">
      <div className="queue-front-panel__head">
        <h2>Top-{queueFront.limit || 25} Queue Front</h2>
        <span className="muted">
          {queueFront.total_in_queue > queueFront.top_n
            ? `Showing top ${queueFront.top_n} of ${queueFront.total_in_queue} in queue`
            : `${queueFront.top_n} in queue`}
        </span>
      </div>
      {queueFront.by_milestone.length === 0 ? (
        <p className="muted">Queue is empty.</p>
      ) : (
        <div className="queue-front-panel__chips">
          {queueFront.by_milestone.map(row => {
            const active = milestoneFilter === row.milestone;
            return (
              <button
                key={row.milestone}
                type="button"
                className={`queue-front-chip${active ? " queue-front-chip--active" : ""}`}
                aria-pressed={active}
                onClick={() => onSelectMilestone(active ? "" : row.milestone)}
              >
                <strong>{row.milestone}</strong>
                <span className="queue-front-chip__count">{row.count}</span>
                <span className="queue-front-chip__split muted">
                  {row.queued} queued · {row.running} running · {row.blocked} blocked
                </span>
              </button>
            );
          })}
        </div>
      )}
    </div> : null}

    {landedVelocity ? <div className="queue-velocity-panel" aria-label="Landed Velocity by Milestone">
      <div className="queue-velocity-panel__head">
        <div>
          <h2>
            Landed Velocity
            {velocitySeries?.partial ? <span className="muted" title="Partial history in window"> ~</span> : null}
          </h2>
          <span className="muted">
            {velocitySeries ? `${velocitySeries.total_landed} landed in ${velocitySeries.window}` : "No data"}
          </span>
        </div>
        <div className="queue-velocity-panel__windows" role="group" aria-label="Landed velocity window">
          {VELOCITY_WINDOWS.map(w => {
            const disabled = landedVelocity[w] === undefined;
            return (
              <button
                key={w}
                type="button"
                className={`btn${windowKey === w ? " queue-velocity-panel__window--active" : ""}`}
                aria-pressed={windowKey === w}
                disabled={disabled}
                onClick={() => setWindowKey(w)}
              >
                {w}
              </button>
            );
          })}
        </div>
      </div>
      {!velocitySeries || velocitySeries.by_milestone.length === 0 ? (
        <p className="muted">No landings in the last {velocitySeries?.window ?? windowKey}.</p>
      ) : (
        <div className="queue-front-panel__chips">
          {velocitySeries.by_milestone.map(row => {
            const active = milestoneFilter === row.milestone;
            return (
              <button
                key={row.milestone}
                type="button"
                className={`queue-front-chip${active ? " queue-front-chip--active" : ""}`}
                aria-pressed={active}
                onClick={() => onSelectMilestone(active ? "" : row.milestone)}
              >
                <strong>{row.milestone}</strong>
                <span className="queue-front-chip__count">{row.count}</span>
                <span className="queue-front-chip__split muted">
                  {row.features} feat · {row.fixes} fix · {row.docs} doc
                </span>
              </button>
            );
          })}
        </div>
      )}
    </div> : null}
  </section>;
}

export function ItemsView({ vantageBaseUrl = "", onQuestionsChanged, waiting, snapshot, error, writesEnabled = false, onMoved, whySource, designsWaiting, noOrderedWork, milestoneBurndown, parallelHeatmap, queueFront, landedVelocity, landings }: { vantageBaseUrl?: string; onQuestionsChanged?: () => void; whySource?: WhySource; designsWaiting?: WaitingRow[]; noOrderedWork?: NoOrderedWorkStatus; waiting?: WaitingRow[]; snapshot?: SnapshotData; error?: Error | null; writesEnabled?: boolean; onMoved?: () => Promise<unknown>; milestoneBurndown?: Record<string, MilestoneBurndownSeries>; parallelHeatmap?: Record<string, ParallelHeatmapSeries>; queueFront?: QueueFrontSummary; landedVelocity?: Record<string, LandedVelocitySeries>; landings?: LandingRow[] }) {
  const [moving, setMoving] = useState<string | null>(null);
  const [moveError, setMoveError] = useState<string | null>(null);
  const [refreshError, setRefreshError] = useState<string | null>(null);
  const moveLock = useRef(false);
  const dragged = useRef<string | null>(null);
  const { routePath, params, set } = useListParams();
  const legacyState = params.get("state") || "";
  const rawTab = params.get("tab") || (legacyState === "landed" ? "landed" : "active");
  const tab: QueueTab = (["active", "owner-blocked", "blocked", "landed"] as const).includes(rawTab as QueueTab)
    ? (rawTab as QueueTab)
    : "active";
  const milestoneFilter = params.get("milestone") || "";
  const klassFilter = params.get("class") || "";
  const sort = params.get("sort") === "item" ? "item" : "place";

  const itemsById = useMemo(() => {
    const map = new Map<string, ItemView>();
    for (const item of snapshot?.items ?? []) map.set(item.item_id, item);
    return map;
  }, [snapshot?.items]);

  const waitingById = useMemo(() => {
    const map = new Map<string, WaitingRow>();
    for (const row of waiting ?? []) {
      if (row.item_id) map.set(row.item_id, row);
    }
    return map;
  }, [waiting]);

  const milestoneBurnDown = useMemo((): MilestoneSummary[] => {
    const items = snapshot?.items ?? [];
    const velocity24h = landedVelocity?.["24h"];
    if (items.length === 0 && !velocity24h) return [];
    const now = Date.now();
    const order: string[] = [];
    const seen = new Set<string>();
    const sorted = [...items].sort((a, b) => {
      const ap = a.place ?? Number.MAX_SAFE_INTEGER;
      const bp = b.place ?? Number.MAX_SAFE_INTEGER;
      if (ap !== bp) return ap - bp;
      return a.item_id.localeCompare(b.item_id);
    });
    for (const item of sorted) {
      const bucket = milestoneBucket(item.roadmap_milestone);
      if (!OPERATIONAL_MILESTONES.has(bucket) && !seen.has(bucket)) {
        seen.add(bucket);
        order.push(bucket);
      }
    }
    if (velocity24h) {
      for (const row of velocity24h.by_milestone) {
        const bucket = milestoneBucket(row.milestone);
        if (!OPERATIONAL_MILESTONES.has(bucket) && !seen.has(bucket) && row.count > 0) {
          seen.add(bucket);
          order.push(bucket);
        }
      }
    }
    for (const op of ["Fixers", "Requests", "Unmilestoned"]) {
      const hasActive = items.some(item => milestoneBucket(item.roadmap_milestone) === op);
      const hasLanded = velocity24h?.by_milestone.some(row => milestoneBucket(row.milestone) === op && row.count > 0) ?? false;
      if (hasActive || hasLanded) {
        order.push(op);
      }
    }
    const map = new Map<string, MilestoneSummary>();
    for (const m of order) {
      map.set(m, { milestone: m, queued: 0, running: 0, blocked: 0, landed24h: 0 });
    }
    if (velocity24h) {
      for (const row of velocity24h.by_milestone) {
        const entry = map.get(milestoneBucket(row.milestone));
        if (entry) entry.landed24h += row.count;
      }
    }
    for (const item of items) {
      const bucket = milestoneBucket(item.roadmap_milestone);
      const entry = map.get(bucket);
      if (!entry) continue;
      const state = item.projected_state.state;
      if (state === "landed") {
        // Terminal landings are absent from the snapshot; count them here only without 24h velocity data.
        if (!velocity24h && item.updated_at_ms >= now - MS_24H) entry.landed24h++;
        continue;
      }
      if (state === "closed" || state === "resolved-elsewhere") continue;
      const w = waitingById.get(item.item_id);
      const plain = plainItemState(w?.class ?? "", state, w?.why);
      if (plain.label === "Running") entry.running++;
      else if (plain.label === "Blocked" || plain.label === "Needs you" || plain.label === "Failing") entry.blocked++;
      else entry.queued++;
    }
    return order.map(m => map.get(m)!);
  }, [snapshot?.items, waitingById, landedVelocity]);

  // Landed items leave the snapshot once they land; the landings feed keeps them listed.
  const landedFromLandings = useMemo(() => {
    const meta = new Map<string, { title: string; category?: string; roadmap_milestone?: string }>();
    const rows: WaitingRow[] = [];
    if (!landings) return { meta, rows: null as WaitingRow[] | null };
    const sorted = landings
      .filter(row => row.kind === "landing" && row.result === "landed" && !!row.item_id)
      .sort((a, b) => (b.at_ms ?? 0) - (a.at_ms ?? 0));
    for (const row of sorted) {
      const id = row.item_id!;
      if (meta.has(id)) continue;
      meta.set(id, { title: row.item_title ?? id, category: row.category, roadmap_milestone: row.roadmap_milestone });
      rows.push({
        item_id: id,
        class: "landed",
        where: "trunk",
        why: row.reason || "landed",
        human_phrase: "Landed on trunk",
        mover: "—",
        since: row.at_ms ? new Date(row.at_ms).toISOString() : "not recorded",
        class_source: "state",
      } as WaitingRow);
    }
    return { meta, rows };
  }, [landings]);

  const rows = useMemo(() => {
    const source: WaitingRow[] = tab === "landed" && landedFromLandings.rows !== null
      ? landedFromLandings.rows
      : tab === "landed"
        ? (snapshot?.items ?? [])
          .filter(item => item.projected_state.state === "landed")
          .sort((a, b) => b.updated_at_ms - a.updated_at_ms)
          .map(item => ({
            item_id: item.item_id,
            place: item.place,
            class: "landed",
            where: "trunk",
            why: item.latest_decision?.reason ?? "landed",
            human_phrase: "Landed on trunk",
            mover: "—",
            since: item.updated_at_ms ? new Date(item.updated_at_ms).toISOString() : "not recorded",
            class_source: "state",
          }))
      : (waiting ?? []);

    const filtered = source.filter(row => {
      if (klassFilter && row.class !== klassFilter) return false;
      if (milestoneFilter) {
        const item = row.item_id ? itemsById.get(row.item_id) : undefined;
        const landed = row.item_id ? landedFromLandings.meta.get(row.item_id) : undefined;
        if (milestoneBucket(item?.roadmap_milestone ?? landed?.roadmap_milestone) !== milestoneFilter) return false;
      }
      if (tab === "owner-blocked") return isOwnerBlockedRow(row);
      if (tab === "blocked") return isBlockedOrStuckRow(row);
      return true;
    });

    if (tab === "landed" && sort === "place") return filtered;
    return filtered.sort(sort === "place" ? waitingOrder : (a, b) => waitingIdentity(a).localeCompare(waitingIdentity(b)));
  }, [waiting, snapshot, tab, milestoneFilter, klassFilter, sort, itemsById, landedFromLandings]);

  const list = useStableList(rows, waitingIdentity, `${routePath}|${tab}|${milestoneFilter}|${klassFilter}|${sort}`);
  const canMove = (row: WaitingRow) => writesEnabled && !!row.item_id && !row.observation && !row.document && tab !== "landed" &&
    !["not-started", "landed", "closed", "resolved-elsewhere"].includes(itemsById.get(row.item_id)?.projected_state.raw_state ?? "");
  const orderedMoves = sort === "place" && writesEnabled && tab !== "landed";
  const movable = list.visible.filter(canMove);
  const move = async (id: string, destination: ItemPlacement) => {
    if (moveLock.current || !list.visible.some(row => row.item_id === id && canMove(row))) return;
    const previous = list.visible.map(waitingIdentity);
    const next = previous.filter(value => value !== id);
    const anchor = "before" in destination ? destination.before : "after" in destination ? destination.after : null;
    if (anchor === id || (anchor !== null && !movable.some(row => row.item_id === anchor))) return;
    const index = anchor === null ? ("to" in destination && destination.to === "last" ? next.length : 0) : next.indexOf(anchor) + ("after" in destination ? 1 : 0);
    next.splice(index, 0, id);
    moveLock.current = true;
    setMoving(id); setMoveError(null); setRefreshError(null);
    if (sort === "place") list.setOrder(next, true);
    try {
      await placeItem(id, destination);
    } catch (error) {
      if (sort === "place") list.setOrder(previous);
      setMoveError(`${id}: ${error instanceof Error ? error.message : String(error)}`);
      moveLock.current = false; setMoving(null); return;
    }
    // A failed read after a confirmed write is not a refused move: keep the new order.
    try {
      if (onMoved) {
        await onMoved();
        // A second writer may restore the old order before this read. A fresh
        // answer is authoritative even when its IDs equal the pre-move answer.
        list.refreshed();
      }
    }
    catch (error) { setRefreshError(`Order saved, but refresh failed: ${error instanceof Error ? error.message : String(error)}`); }
    finally { moveLock.current = false; setMoving(null); }
  };
  useRowKeys(list.visible.map(waitingIdentity), list.focused, list.focus, id => list.visible.find(row => waitingIdentity(row) === id)?.observation || list.visible.find(row => waitingIdentity(row) === id)?.document ? currentRoute() : `/item/${encodeURIComponent(id)}`, (id, delta) => {
    if (!orderedMoves || moveLock.current) return;
    const at = list.visible.findIndex(row => row.item_id === id);
    const anchor = at >= 0 ? list.visible[at + delta] : undefined;
    if (anchor && canMove(anchor)) void move(id, delta < 0 ? { before: anchor.item_id } : { after: anchor.item_id });
  });
  const dropAt = (anchor: string, after = false) => {
    const id = dragged.current; dragged.current = null;
    if (id && orderedMoves) void move(id, after ? { after: anchor } : { before: anchor });
  };
  const vantageHref = vantageBaseUrl ? `${vantageBaseUrl.replace(/\/$/, "")}/questions` : "";
  return <main className="home ledger queue-page" data-testid="stable-list" ref={list.listRef}>
    <div className="queue-page__head">
      <div>
        <h1>Queue &amp; Priorities</h1>
        <p className="muted">Work in priority order — plain-English status and why any item is waiting.</p>
      </div>
      {writesEnabled ? <span className="queue-page__write-hint muted">Writes enabled · Press <code>n</code> or use New idea above to file an idea</span> : <span className="muted">Read-only view</span>}
    </div>
    {milestoneBurnDown.length > 0 ? <section className="queue-milestones" aria-label="Milestone Burn-Down">
      {milestoneBurnDown.map(ms => {
        const active = milestoneFilter === ms.milestone;
        return <button key={ms.milestone} type="button" className={`queue-milestone${active ? " queue-milestone--active" : ""}`} aria-pressed={active} onClick={() => set("milestone", active ? "" : ms.milestone)}>
          <strong className="queue-milestone__name">{ms.milestone}</strong>
          <span className="queue-milestone__counts">
            <span>{ms.queued} queued</span>
            <span>{ms.running} running</span>
            <span>{ms.blocked} blocked</span>
            <span>{ms.landed24h} landed (24h)</span>
          </span>
        </button>;
      })}
    </section> : null}
    <QueueFrontAndVelocity
      queueFront={queueFront}
      landedVelocity={landedVelocity}
      milestoneFilter={milestoneFilter}
      onSelectMilestone={ms => set("milestone", ms)}
    />
    <MilestoneBurndownChart
      burndown={milestoneBurndown}
      selectedMilestone={milestoneFilter}
      onSelectMilestone={ms => set("milestone", milestoneFilter === ms ? "" : ms)}
    />
    <ParallelActivityHeatmap
      parallelHeatmap={parallelHeatmap}
      milestoneFilter={milestoneFilter}
      onSelectMilestone={ms => set("milestone", ms)}
    />
    {tab !== "landed" && waiting ? <WhySourceLine source={whySource} /> : null}
    {tab !== "landed" && waiting ? <NoOrderedWorkBanner status={noOrderedWork} baseUrl={vantageBaseUrl} /> : null}
    {moveError ? <p role="alert">Move refused: {moveError}</p> : null}
    {refreshError ? <p role="alert">{refreshError}</p> : null}
    <div className="ledger__filters queue-tabs" role="tablist" aria-label="Queue views">
      {([
        ["active", "Active Queue"],
        ["owner-blocked", "Owner-Blocked"],
        ["blocked", "Blocked / Stuck"],
        ["landed", "Recently Landed"],
      ] as const).map(([value, label]) => <button key={value} type="button" role="tab" aria-selected={tab === value} aria-pressed={tab === value} onClick={() => set("tab", value)}>{label}</button>)}
      <label>Sort <select aria-label="Sort" value={sort} onChange={event => set("sort", event.target.value)}><option value="place">Priority</option><option value="item">ID</option></select></label>
      {milestoneFilter ? <button type="button" className="btn" onClick={() => set("milestone", "")}>Clear milestone: {milestoneFilter}</button> : null}
      {tab === "owner-blocked" ? (vantageHref
        ? <a className="btn queue-vantage-handoff" href={vantageHref} target="_blank" rel="noreferrer">Open in Vantage ↗</a>
        : <a className="btn queue-vantage-handoff" href="/roadmap">Open in Vantage ↗</a>) : null}
    </div>
    <details><summary>Keyboard shortcuts</summary><p>j / k: focus next / previous row · Enter: open item · u: Pulse</p><p>J: move down one visible row · K: move up one visible row (writes enabled, priority order)</p></details>
    <div className="ledger__newer">{list.updates ? <button type="button" disabled={moving !== null} onClick={list.accept}>{list.newer ? `${list.newer} newer ↑` : `${list.updates} updates ↑`}</button> : null}{list.orderChanged && moving === null ? <button type="button" onClick={list.accept}>order changed ↑</button> : null}</div>
    {error ? <p role="alert">Queue unavailable: {error.message}</p> : (tab === "landed" ? snapshot === undefined : waiting === undefined) ? <p role="status">Loading queue…</p> : list.visible.length === 0 ? <p>No items in this view.</p> :
      <table><thead><tr>{["#", "Work item", "Category", "State", "Status / Skip reason", ...(writesEnabled ? ["Order"] : [])].map(label => <th key={label}>{label}</th>)}</tr></thead><tbody>{list.visible.map(row => {
        const item = row.item_id ? itemsById.get(row.item_id) : undefined;
        const identity = waitingIdentity(row);
        const landedMeta = landedFromLandings.meta.get(row.item_id ?? "");
        const title = item?.title || landedMeta?.title || row.observation || row.document || row.item_id;
        const category = formatCategoryBadge(item?.category ?? landedMeta?.category);
        const stateBadge = plainItemState(row.class, item?.projected_state.state, row.why);
        const reasonText = tab === "landed" ? "Landed on trunk" : plainSkipReason(row, itemsById);
        return <tr key={identity} data-row-id={identity} tabIndex={0} data-focused={list.focused === identity} onFocus={() => list.focus(identity)}
          onDragOver={event => { if (orderedMoves && dragged.current && canMove(row) && !moveLock.current) { event.preventDefault(); event.dataTransfer.dropEffect = "move"; } }}
          onDrop={event => {
            if (!orderedMoves || !canMove(row) || !dragged.current || moveLock.current) return;
            event.preventDefault();
            const rect = event.currentTarget.getBoundingClientRect();
            const below = event.clientY > rect.top + rect.height / 2;
            const next = movable[movable.findIndex(value => value.item_id === row.item_id) + 1];
            if (below && next) dropAt(next.item_id);
            else dropAt(row.item_id, below);
          }}>
          <td className="num">{row.place ?? "—"}</td>
          <td>
            <div className="queue-item">
              {row.observation || row.document
                ? <span className="queue-item__title">{title}</span>
                : <a className="queue-item__title" href={`/item/${encodeURIComponent(row.item_id)}`}>{title}</a>}
              {(item?.title || (landedMeta?.title && landedMeta.title !== row.item_id)) && row.item_id
                ? <span className="queue-item__id muted"><code>{row.item_id}</code>{item?.kind === "idea" ? <> <span className="chip">idea</span></> : null}</span>
                : item?.kind === "idea" ? <span className="chip">idea</span> : null}
              {(row.split_part ?? item?.split_part) ? <span className="muted"> ({(row.split_part ?? item?.split_part)!.parent_title ? `${(row.split_part ?? item?.split_part)!.parent_title} · ` : ""}part {(row.split_part ?? item?.split_part)!.part_label})</span> : null}
              {item?.split_progress ? <span className="muted"> · {item.split_progress}</span> : null}
              {item?.latest_run ? <span className="muted"><EntityLink kind="run" id={item.latest_run.run_id} state={item.latest_run.state} />{item.latest_run.seat ? ` · ${item.latest_run.seat}` : ""}</span> : null}
            </div>
          </td>
          <td>{category ? <span className={`category-badge category-badge--${category.toLowerCase()}`}>{category}</span> : <span className="muted">—</span>}</td>
          <td><span className={`plain-state plain-state--${stateBadge.tone}`} data-state-tone={stateBadge.tone}><span aria-hidden="true">{stateBadge.symbol}</span> {stateBadge.label}</span></td>
          <td>
            {reasonText}
            {row.observation && row.mover ? <p className="muted">{row.mover}</p> : null}
            {row.graph_changes?.map((change, index) => <p key={index} className="muted">{change}</p>)}
            <RowQuestions row={row} baseUrl={vantageBaseUrl} writesEnabled={writesEnabled} onChanged={onQuestionsChanged} />
          </td>
          {writesEnabled ? <td>{canMove(row) ? <>
            {orderedMoves ? <button type="button" className="ledger__drag" aria-label={`Drag ${row.item_id}`} disabled={moving !== null} draggable={moving === null}
              onDragStart={event => { dragged.current = row.item_id; event.dataTransfer.effectAllowed = "move"; event.dataTransfer.setData("text/plain", row.item_id); list.focus(identity); }}
              onDragEnd={() => { dragged.current = null; }}>↕</button> : null}
            <button type="button" aria-label={`Move ${row.item_id} to top`} disabled={moving !== null} onClick={() => void move(row.item_id, { to: "first" })}>Move to top</button>
          </> : null}</td> : null}
        </tr>;
      })}</tbody>{orderedMoves && movable.length ? <tfoot><tr><td colSpan={writesEnabled ? 6 : 5}
        onDragOver={event => { if (dragged.current && !moveLock.current) { event.preventDefault(); event.dataTransfer.dropEffect = "move"; } }}
        onDrop={event => { event.preventDefault(); dropAt(movable[movable.length - 1].item_id, true); }}>Drop here to move below the last row</td></tr></tfoot> : null}</table>}
    {tab !== "landed" ? <DesignsWaiting designs={designsWaiting} /> : null}
  </main>;
}

export function PassSpend({ pass }: { pass: PassRow }) {
  return <>{([
    ["Spend started in this loop", pass.spend_started_in_loop],
    ["Spend carried over from earlier loops", pass.spend_carried_over],
  ] as const).map(([label, total]) => <p key={label}>{label}: {total ?
    `${total.runs > 0 && total.tokens_unreported === total.runs ? "tokens unknown" : `${total.tokens_unreported ? "≥ " : ""}${total.tokens} tokens`} · ${total.runs > 0 && total.cost_unreported === total.runs ? "cost unknown" : `${total.cost_unreported ? "≥ " : ""}$${total.cost_usd.toFixed(6)}`} · ${total.tokens_unreported} unrecorded runs` : "not recorded"}</p>)}</>;
}

function answer(pass: PassRow): string {
  const decisions = (pass.decisions ?? []).map(decision => [decision.item_id, decision.place ?? "—", decision.action, decision.reason, decision.lane_id ?? "", decision.run_id ?? ""]);
  decisions.sort((a, b) => JSON.stringify(a).localeCompare(JSON.stringify(b)));
  return JSON.stringify([decisions, pass.session_id ?? null, pass.stop ?? null, pass.detail ?? null, pass.phases ?? null, pass.spend_started_in_loop ?? null, pass.spend_carried_over ?? null]);
}
export function foldPasses(passes: PassRow[]) {
  const groups: { pass: PassRow; count: number; oldest: number }[] = [];
  for (const pass of newestPasses(passes)) {
    const previous = groups[groups.length - 1];
    if (previous && answer(previous.pass) === answer(pass)) { previous.count++; previous.oldest = pass.dispatched_at_ms; }
    else groups.push({ pass, count: 1, oldest: pass.dispatched_at_ms });
  }
  return groups;
}
function changed(pass: PassRow, older?: PassRow): string {
  if (!older) return "first recorded answer";
  const old = new Map(older.decisions.map(row => [row.item_id, row]));
  const changes = pass.decisions.flatMap(row => {
    const before = old.get(row.item_id);
    old.delete(row.item_id);
    return before && JSON.stringify([before.action, before.reason, before.lane_id, before.run_id]) === JSON.stringify([row.action, row.reason, row.lane_id, row.run_id]) ? [] : [`${row.item_id}: ${before ? `${before.action} · ${before.reason}` : "not present"} → ${row.action} · ${row.reason}`];
  });
  return [...changes, ...[...old.keys()].map(id => `${id}: no longer present`)].join("; ") || "session, stop detail or phases changed";
}
export function PassesView({ passes, error, more = false, loadingOlder = false, onOlder }: { passes?: PassRow[]; error?: Error | null; more?: boolean; loadingOlder?: boolean; onOlder?: () => void }) {
  const { params, set } = useListParams();
  const item = params.get("item") || "";
  const action = params.get("action") || "";
  const session = params.get("session") || "";
  const range = params.get("range") || "24h";
  const showHolds = params.get("holds") !== "hide";
  const ordered = newestPasses(passes ?? []);
  const cutoff = range === "all" ? -Infinity : Date.now() - ({ "24h": 86400000, "7d": 604800000, "30d": 2592000000 }[range] ?? 86400000);
  const filtered = ordered.filter(pass => pass.dispatched_at_ms >= cutoff && (!session || pass.session_id === session) &&
    (!item || pass.decisions.some(row => row.item_id === item)) && (!action || pass.decisions.some(row => row.action === action && (!item || row.item_id === item))) &&
    (showHolds || pass.decisions.some(row => row.action !== "hold")));
  // Fold the complete ledger first: hiding an intervening pass must not manufacture a streak.
  const groups = foldPasses(ordered);
  const allowed = new Set(filtered.map(pass => pass.dispatched_at_ms));
  const matchingGroups = groups.filter(group => allowed.has(group.pass.dispatched_at_ms));
  const list = useStableList(matchingGroups, group => passStamp(group.pass.dispatched_at_ms), `${range}|${item}|${action}|${session}|${showHolds}`);
  useRowKeys(list.visible.map(group => passStamp(group.pass.dispatched_at_ms)), list.focused, list.focus, id => `/pass/${id}`);
  const latest = ordered[0];
  return <main className="home ledger" data-testid="stable-list" ref={list.listRef}>
    <h1>Passes</h1>
    <div className="ledger__filters"><label>Range <select value={range} onChange={event => set("range", event.target.value)}>{["24h", "7d", "30d", "all"].map(value => <option key={value}>{value}</option>)}</select></label>
      <label>Item <input title="Filters to passes that touched this item" value={item} onChange={event => set("item", event.target.value)} /></label>
      <label>Action <select value={action} onChange={event => set("action", event.target.value)}><option value="">All actions</option>{[...new Set(ordered.flatMap(pass => pass.decisions.map(row => row.action)))].sort().map(value => <option key={value} value={value}>{value}</option>)}</select></label>
      <label><input type="checkbox" checked={showHolds} onChange={event => set("holds", event.target.checked ? "" : "hide")} />show passes where nothing moved</label>
    </div>
    {more ? <p>Older passes have not been loaded; filters search the loaded history. <button type="button" disabled={loadingOlder} onClick={onOlder}>Load older passes</button></p> : null}
    {latest ? <p>Session {latest.session_id || "not recorded"} · {latest.stop || "stop not recorded"} · {latest.detail || "detail not recorded"}</p> : null}
    <div className="ledger__newer">{list.updates ? <button type="button" onClick={list.accept}>{list.newer ? `${list.newer} newer ↑` : `${list.updates} updates ↑`}</button> : null}</div>
    {error ? <p role="alert">Passes refused: {error.message}</p> : passes === undefined ? <p role="status">Reading passes…</p> : list.visible.length === 0 ? <p>No pass in this range.{latest ? <> Newest recorded: <EntityLink kind="pass" id={passStamp(latest.dispatched_at_ms)} /></> : " No pass recorded."}</p> : list.visible.map((group, index) => {
      const { pass, count } = group;
      const id = passStamp(pass.dispatched_at_ms);
      const older = groups[groups.findIndex(row => row.pass.dispatched_at_ms === pass.dispatched_at_ms) + 1]?.pass;
      return <section key={id} data-row-id={id} tabIndex={0} data-testid="pass-group" data-focused={list.focused === id} onFocus={() => list.focus(id)}>
        <EntityLink kind="pass" id={id} /> · {passCounts(pass)} {count > 1 ? `· ×${count} passes since ${passStamp(group.oldest)}, same answer` : null}
        <p>changed: <EntityText value={changed(pass, older)} passes={passes} /></p>
        <p>phases {pass.phases ? Object.entries(pass.phases).map(([name, ms]) => `${name.replace("_ms", "")} ${ms === null ? "—" : `${ms}ms`}`).join(" · ") : "— · no timing row"}</p>
        <PassSpend pass={pass} />
        <details open={index < 2 ? true : undefined}><summary>Decisions</summary><ul>{pass.decisions.filter(row => (!item || row.item_id === item) && (!action || row.action === action)).map((row, i) => <li key={`${row.item_id}-${i}`}>
          {row.action} · <EntityLink kind="item" id={row.item_id} /> · {row.reason} {row.lane_id ? <EntityLink kind="lane" id={row.lane_id} /> : null} {row.run_id ? <EntityLink kind="run" id={row.run_id} /> : null}{row.seat ? ` · ${row.seat}` : ""}
        </li>)}</ul></details>
      </section>;
    })}
  </main>;
}
