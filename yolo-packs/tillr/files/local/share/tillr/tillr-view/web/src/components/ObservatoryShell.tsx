import { useEffect, useState, type ReactNode } from "react";
import { isNonLandingStore } from "../models/board";
import type { ApiEnvelope, PassRow, SnapshotData } from "../models/types";
import { LoopSummary } from "./Home";
import { BackendAlarms } from "./BackendAlarms";
import { NewIdea } from "./NewIdea";
import { Glossary } from "./Glossary";
import { refusalCode } from "./RefusalState";

const NAV = [["Home", "/"], ["Items", "/items"], ["Alerts", "/alerts"], ["Audit Loops", "/audits"], ["Graph", "/graph"], ["Passes", "/passes"], ["Runs", "/runs"], ["Performance", "/performance"], ["Trunk", "/trunk"], ["Questions", "/questions"], ["Designs", "/designs"], ["Roadmap", "/roadmap"], ["Admin", "/admin"]];
export function ObservatoryShell({ children, route, snapshot, snapshotError, passes, passesError, live, paused, onPause, onRefresh }: {
  children: ReactNode; route: string; snapshot?: ApiEnvelope<SnapshotData>; snapshotError: Error | null;
  passes?: PassRow[]; passesError?: Error | null; live: boolean; paused: boolean;
  onPause: () => void; onRefresh: () => void;
}) {
  const [clock, setClock] = useState(Date.now);
  useEffect(() => {
    setClock(Date.now());
    const timer = window.setInterval(() => setClock(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [paused]);
  const snapshotMismatch = snapshotError != null && refusalCode(snapshotError) === "unknown-route";
  const pageOwnsPassFailure = ["/", "/passes"].includes(route.split("?")[0]);
  const summaryError = passesError && refusalCode(passesError) === "unknown-route" && (pageOwnsPassFailure || snapshotMismatch) ? null : passesError;
  const generated = snapshot ? Date.parse(snapshot.snapshot.generated_at) : NaN;
  const age = Number.isFinite(generated) ? Math.max(0, Math.floor((clock - generated) / 1000)) : null;
  const nonLanding = isNonLandingStore(snapshot?.data);
  const navItems = nonLanding ? NAV.filter(([, url]) => url !== "/trunk") : NAV;
  return <Glossary className="observatory-shell">
    <div className="observatory-shell__sticky">
      <BackendAlarms alarms={snapshot?.data.alarms} />
      <header className="observatory-nav">
        <strong>tillr</strong><nav aria-label="Observatory">{navItems.map(([label, url]) => <a key={url} href={url}
          aria-current={route.split("?")[0] === url ? "page" : undefined}>{label}</a>)}</nav>
        <span className="observatory-nav__freshness">{paused ? "paused" : live ? "live" : "polling"} · seq {snapshot?.snapshot.event_head_seq ?? "not recorded"} · {age === null ? "age not recorded" : `${age}s old`}</span>
        <NewIdea key={snapshot?.snapshot.store_path ?? ""} enabled={snapshot?.snapshot.writes_enabled === true} items={snapshot?.data.items ?? []} store={snapshot?.snapshot.store_path ?? ""} onSaved={() => onRefresh()} />
        <button type="button" onClick={onPause}>{paused ? "Resume updates" : "Pause updates"}</button>
        <button type="button" onClick={onRefresh}>Refresh</button>
      </header>
      {snapshotError && !snapshotMismatch ? <p role="alert">Snapshot refused: {snapshotError.message}</p> : null}
      <LoopSummary drain={snapshot?.data.drain_summary} readError={snapshotMismatch ? null : snapshotError} snapshot={snapshot?.data} passes={passes} error={summaryError} now={clock} />
    </div>
    {children}
  </Glossary>;
}
