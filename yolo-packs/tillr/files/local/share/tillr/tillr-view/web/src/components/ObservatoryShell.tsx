import { useEffect, useRef, useState, type ReactNode } from "react";
import { isNonLandingStore } from "../models/board";
import { loopAlive } from "../models/loop";
import type { ApiEnvelope, PassRow, SnapshotData } from "../models/types";
import { LoopSummary } from "./Home";
import { BackendAlarms } from "./BackendAlarms";
import { NewIdea } from "./NewIdea";
import { Glossary } from "./Glossary";
import { refusalCode } from "./RefusalState";

const PRIMARY_NAV: ReadonlyArray<readonly [string, string]> = [
  ["Pulse", "/"],
  ["Queue", "/queue"],
  ["Trunk", "/trunk"],
  ["Trace & Cost", "/trace"],
  ["Benchmarks", "/benchmarks"],
];

const INTERNALS_NAV: ReadonlyArray<readonly [string, string]> = [
  ["Performance", "/performance"],
  ["Runs", "/runs"],
  ["Passes", "/internals/passes"],
  ["Graph", "/internals/graph"],
  ["Alerts", "/internals/alerts"],
  ["Designs", "/internals/designs"],
  ["Admin", "/internals/admin"],
];

/** The Trace & Cost page keeps a single compact top bar; the other pages keep the full header. */
function isCompactRoute(path: string): boolean {
  return path === "/trace" || path.startsWith("/trace/");
}

function isPrimaryActive(url: string, path: string): boolean {
  if (url === "/") return path === "/";
  if (url === "/queue") return path === "/queue" || path === "/items" || path === "/questions";
  if (url === "/trunk") return path === "/trunk" || path.startsWith("/landing/");
  if (url === "/trace") return path === "/trace" || path.startsWith("/trace/");
  if (url === "/benchmarks") return path === "/benchmarks" || path.startsWith("/benchmarks/");
  return path === url;
}

export function ObservatoryShell({ children, route, snapshot, snapshotError, passes, passesError, live, paused, onPause, onRefresh }: {
  children: ReactNode; route: string; snapshot?: ApiEnvelope<SnapshotData>; snapshotError: Error | null;
  passes?: PassRow[]; passesError?: Error | null; live: boolean; paused: boolean;
  onPause: () => void; onRefresh: () => void;
}) {
  const [clock, setClock] = useState(Date.now);
  const [internalsOpen, setInternalsOpen] = useState(false);
  const internalsRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    setClock(Date.now());
    const timer = window.setInterval(() => setClock(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [paused]);

  useEffect(() => {
    setInternalsOpen(false);
  }, [route]);

  useEffect(() => {
    if (!internalsOpen) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") setInternalsOpen(false);
    };
    const onPointerDown = (event: MouseEvent) => {
      if (internalsRef.current && event.target instanceof Node && !internalsRef.current.contains(event.target)) {
        setInternalsOpen(false);
      }
    };
    document.addEventListener("keydown", onKeyDown);
    document.addEventListener("mousedown", onPointerDown);
    return () => {
      document.removeEventListener("keydown", onKeyDown);
      document.removeEventListener("mousedown", onPointerDown);
    };
  }, [internalsOpen]);

  const routePath = route.split("?")[0];
  const snapshotMismatch = snapshotError != null && refusalCode(snapshotError) === "unknown-route";
  const pageOwnsPassFailure = ["/", "/passes", "/internals/passes"].includes(routePath);
  const summaryError = passesError && refusalCode(passesError) === "unknown-route" && (pageOwnsPassFailure || snapshotMismatch) ? null : passesError;
  const generated = snapshot ? Date.parse(snapshot.snapshot.generated_at) : NaN;
  const age = Number.isFinite(generated) ? Math.max(0, Math.floor((clock - generated) / 1000)) : null;
  const nonLanding = isNonLandingStore(snapshot?.data);
  const navItems = nonLanding ? PRIMARY_NAV.filter(([, url]) => url !== "/trunk") : PRIMARY_NAV;
  const internalsActive = INTERNALS_NAV.some(([, url]) => routePath === url || routePath.startsWith(`${url}/`));
  const compact = isCompactRoute(routePath);
  const alarmCount = snapshot?.data.alarms?.length ?? 0;
  const drain = snapshot?.data.drain_summary;
  const loopState = snapshot == null ? "no snapshot" : loopAlive(drain, clock) ? "RUNNING" : "STOPPED";
  const configuredLanes = drain?.session?.lanes?.length;
  const runningLabel = configuredLanes ? `${drain?.running_runs ?? 0}/${configuredLanes}` : `${drain?.running_runs ?? 0}`;

  return <Glossary className="observatory-shell">
    <div className="observatory-shell__sticky">
      {compact ? <>
      <header className="observatory-nav observatory-nav--compact">
        <strong>tillr</strong>
        <nav aria-label="Observatory">{navItems.map(([label, url]) => <a key={url} href={url}
          aria-current={isPrimaryActive(url, routePath) ? "page" : undefined}>{label}</a>)}</nav>
        <div className="observatory-internals" ref={internalsRef}>
          <button
            type="button"
            className="observatory-internals__toggle"
            aria-expanded={internalsOpen}
            aria-haspopup="menu"
            data-active={internalsActive ? "true" : undefined}
            onClick={() => setInternalsOpen(open => !open)}
          >
            Internals ▾
          </button>
          {internalsOpen ? (
            <div className="observatory-internals__menu" role="menu" aria-label="Internals">
              {INTERNALS_NAV.map(([label, url]) => (
                <a
                  key={url}
                  href={url}
                  role="menuitem"
                  aria-current={routePath === url || routePath.startsWith(`${url}/`) ? "page" : undefined}
                  onClick={() => setInternalsOpen(false)}
                >
                  {label}
                </a>
              ))}
            </div>
          ) : null}
        </div>
        <span className="observatory-status-pill" data-state={loopState.toLowerCase().replace(" ", "-")}>
          {loopState === "RUNNING" ? `RUNNING · ${runningLabel}` : loopState}
        </span>
        {alarmCount > 0 ? <details className="observatory-alarm-pill">
          <summary>{alarmCount} {alarmCount === 1 ? "alarm" : "alarms"}</summary>
          <BackendAlarms alarms={snapshot?.data.alarms} />
        </details> : null}
        <button type="button" onClick={onPause}>{paused ? "Resume" : "Pause"}</button>
        <button type="button" onClick={onRefresh}>Refresh</button>
      </header>
      {snapshotError && !snapshotMismatch ? <p role="alert">Snapshot refused: {snapshotError.message}</p> : null}
      </> : <>
      <BackendAlarms alarms={snapshot?.data.alarms} />
      <header className="observatory-nav">
        <strong>tillr</strong>
        <nav aria-label="Observatory">{navItems.map(([label, url]) => <a key={url} href={url}
          aria-current={isPrimaryActive(url, routePath) ? "page" : undefined}>{label}</a>)}</nav>
        <div className="observatory-internals" ref={internalsRef}>
          <button
            type="button"
            className="observatory-internals__toggle"
            aria-expanded={internalsOpen}
            aria-haspopup="menu"
            data-active={internalsActive ? "true" : undefined}
            onClick={() => setInternalsOpen(open => !open)}
          >
            Internals ▾
          </button>
          {internalsOpen ? (
            <div className="observatory-internals__menu" role="menu" aria-label="Internals">
              {INTERNALS_NAV.map(([label, url]) => (
                <a
                  key={url}
                  href={url}
                  role="menuitem"
                  aria-current={routePath === url || routePath.startsWith(`${url}/`) ? "page" : undefined}
                  onClick={() => setInternalsOpen(false)}
                >
                  {label}
                </a>
              ))}
            </div>
          ) : null}
        </div>
        <span className="observatory-nav__freshness">{paused ? "paused" : live ? "live" : "polling"} · seq {snapshot?.snapshot.event_head_seq ?? "not recorded"} · {age === null ? "age not recorded" : `${age}s old`}</span>
        <NewIdea key={snapshot?.snapshot.store_path ?? ""} enabled={snapshot?.snapshot.writes_enabled === true} items={snapshot?.data.items ?? []} store={snapshot?.snapshot.store_path ?? ""} onSaved={() => onRefresh()} />
        <button type="button" onClick={onPause}>{paused ? "Resume updates" : "Pause updates"}</button>
        <button type="button" onClick={onRefresh}>Refresh</button>
      </header>
      {snapshotError && !snapshotMismatch ? <p role="alert">Snapshot refused: {snapshotError.message}</p> : null}
      <LoopSummary drain={snapshot?.data.drain_summary} readError={snapshotMismatch ? null : snapshotError} snapshot={snapshot?.data} passes={passes} error={summaryError} now={clock} />
      </>}
    </div>
    {children}
  </Glossary>;
}
