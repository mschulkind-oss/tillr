import { DocumentIndexNotice } from "./components/DocumentIndexNotice";
import { lazy, Suspense, useEffect, useState } from "react";
import { AlertPage, AlertsHandlingPage, AlertsLedger } from "./components/AlertsPage";
import { AuditsPage } from "./components/AuditsPage";
import { DesignsPage } from "./components/Designers";
import { LanePage } from "./components/LanePage";
import { Home } from "./components/Home";
import { RunsPage } from "./components/RunsPage";
import { AdminPage } from "./components/AdminPage";
import { ItemsView, PassesView } from "./components/ItemsPasses";
import { ItemPage, RunPage } from "./components/ItemRunPages";
import { PerformanceView, CheckView } from "./components/PerformanceView";
import { ObservatoryShell } from "./components/ObservatoryShell";
import { TrunkView, useTrunkRoute } from "./components/TrunkView";
import { RoadmapView } from "./components/RoadmapView";
import { EntityLink, ENTITY_KINDS, type EntityKind } from "./components/EntityLink";
import { RefusalState, refusalCode } from "./components/RefusalState";
import { useControlRoomQuery, useLandingsQuery, useLanesQuery, usePassesQuery, usePassHistoryQuery, useRoadmapQuery, useDesignsQuery, useRefreshAll, useSnapshotQuery, useWaitingQuery } from "./models/queries";
import { useObservatorySocket } from "./models/socket";
import { RenderTimer, usePagePerf } from "./models/perfHooks";
import { navigate, useLinkInterception, useScreenRoute } from "./models/route";

const DependencyGraph = lazy(() => import("./components/DependencyGraph").then(module => ({ default: module.DependencyGraph })));
const TraceCostPage = lazy(() => import("./components/TraceCostPage").then(module => ({ default: module.TraceCostPage })));
const BenchmarksPage = lazy(() => import("./components/BenchmarksPage").then(module => ({ default: module.BenchmarksPage })));

/** Replace old inspection links, preserving their artifact/tab selection. The older
 * query-only item spelling is also accepted; it never opens a second board layout. */
export function App() {
  const route = useScreenRoute(), path = route.split("?")[0];
  useLinkInterception();
  usePagePerf(route);
  const params = new URLSearchParams(route.split("?")[1]);
  const home = path === "/";
  const queueOpen = path === "/queue" || path === "/items" || path === "/questions";
  const passesOpen = path === "/passes" || path === "/internals/passes";
  const graphOpen = path === "/graph" || path === "/internals/graph";
  const tier1AlertsOpen = path === "/alerts";
  const tier2AlertsOpen = path === "/internals/alerts";
  const alertOpen = path.startsWith("/alert/");
  const auditsOpen = path === "/audits";
  const designsOpen = path === "/designs" || path.startsWith("/design/") || path === "/internals/designs" || path.startsWith("/internals/design/");
  const runsOpen = path === "/runs";
  const traceOpen = path === "/trace" || path.startsWith("/trace/");
  const benchmarksOpen = path === "/benchmarks" || path.startsWith("/benchmarks/");
  const adminOpen = path === "/admin" || path.startsWith("/admin/") || path === "/internals/admin" || path.startsWith("/internals/admin/");
  const itemOpen = path.startsWith("/item/"), runOpen = path.startsWith("/run/");
  const kind = path.split("/")[1]; let id = path.split("/").slice(2).join("/");
  try { id = decodeURIComponent(id); } catch { /* The refusal retains the malformed id. */ }
  let designPath: string | undefined;
  if (path.startsWith("/design/")) designPath = path.slice("/design/".length);
  else if (path.startsWith("/internals/design/")) designPath = path.slice("/internals/design/".length);
  if (designPath !== undefined) {
    try { designPath = decodeURIComponent(designPath); } catch { /* retain malformed path */ }
  }

  useEffect(() => {
    if (path === "/items") {
      const search = params.size ? `?${params}` : "";
      navigate(`/queue${search}`, { replace: true });
    } else if (path === "/questions") {
      const next = new URLSearchParams(params);
      next.set("tab", "owner-blocked");
      navigate(`/queue?${next}`, { replace: true });
    }
  }, [path, route]);

  const [paused, setPaused] = useState(false);
  const { live } = useObservatorySocket({ paused });
  const snapshot = useSnapshotQuery(live, paused), passes = usePassesQuery(true, paused);
  const [historyPages, setHistoryPages] = useState(1);
  const range = params.get("range") || "24h";
  useEffect(() => setHistoryPages(1), [range]);
  const passHistory = usePassHistoryQuery(range, historyPages, passesOpen, paused);
  const waiting = useWaitingQuery(queueOpen || graphOpen, paused);
  const controlRoom = useControlRoomQuery(live, paused, home || tier1AlertsOpen || queueOpen);
  const roadmapOpen = path === "/roadmap", roadmap = useRoadmapQuery(roadmapOpen, paused);
  const vantageBaseUrl = snapshot.data?.snapshot.vantage_base_url ?? "";
  const designs = useDesignsQuery(designsOpen, paused);
  const landings = useLandingsQuery(queueOpen, paused);
  const lanes = useLanesQuery(runsOpen || kind === "lane", paused, kind === "lane", kind === "lane" ? id : undefined);
  const trunk = useTrunkRoute();
  const { refresh } = useRefreshAll();
  const onPause = () => { setPaused(!paused); if (paused) refresh(); };
  let screen;
  if (snapshot.error) screen = <main className="home"><RefusalState code={refusalCode(snapshot.error)} message={snapshot.error.message} onRetry={refresh} /></main>;
  else if (home) screen = <Home controlRoom={controlRoom.data?.data} controlRoomError={controlRoom.error} snapshot={snapshot.data?.data} vantageBaseUrl={vantageBaseUrl} />;
  else if (roadmapOpen) screen = <RoadmapView data={roadmap.data?.data} error={roadmap.error} pending={roadmap.isPending} baseUrl={vantageBaseUrl} onRetry={() => void roadmap.refetch()} />;
  else if (tier1AlertsOpen) screen = <AlertsHandlingPage data={controlRoom.data?.data.alerts} error={controlRoom.error} />;
  else if (tier2AlertsOpen) screen = <AlertsLedger route={route} live={live} paused={paused} />;
  else if (alertOpen && id) screen = <AlertPage key={id} id={id} live={live} paused={paused} />;
  else if (auditsOpen) screen = <AuditsPage route={route} live={live} paused={paused} />;
  else if (kind === "lane" && id) screen = <LanePage key={id} id={id} lanes={lanes.data?.data} error={lanes.error} live={live} paused={paused} configured={snapshot.data?.data.drain_summary.session?.lanes} />;
  else if (adminOpen) screen = <AdminPage route={route} />;
  else if (runsOpen) screen = <RunsPage lanes={lanes.data?.data} lanesError={lanes.error} configured={snapshot.data?.data.drain_summary.session?.lanes} items={snapshot.data?.data.items} />;
  else if (benchmarksOpen) screen = <Suspense fallback={<main className="home"><h1>Benchmarks</h1><p>Loading benchmark explorer…</p></main>}><BenchmarksPage runId={path.startsWith("/benchmarks/") && id ? id : undefined} route={route} paused={paused} /></Suspense>;
  else if (traceOpen) screen = <Suspense fallback={<main className="home"><h1>Trace &amp; Cost</h1><p>Loading trace workspace…</p></main>}><TraceCostPage itemId={path.startsWith("/trace/") ? id : undefined} live={live} paused={paused} /></Suspense>;
  else if (designsOpen) screen = <DesignsPage data={designs.data?.data} error={designs.error} pending={designs.isPending} onRetry={() => void designs.refetch()} path={designPath} />;
  else if (queueOpen) screen = <ItemsView vantageBaseUrl={vantageBaseUrl} onQuestionsChanged={() => void waiting.refetch()} waiting={waiting.data?.data} whySource={waiting.data?.whySource} designsWaiting={waiting.data?.designsWaiting} noOrderedWork={waiting.data?.noOrderedWork} snapshot={snapshot.data?.data} error={waiting.error ?? snapshot.error} writesEnabled={snapshot.data?.snapshot.writes_enabled === true} onMoved={() => Promise.all([waiting.refetch(), snapshot.refetch()])} milestoneBurndown={controlRoom.data?.data.milestone_burndown} parallelHeatmap={controlRoom.data?.data.parallel_heatmap} queueFront={controlRoom.data?.data.queue_front} landedVelocity={controlRoom.data?.data.landed_velocity} landings={landings.data?.data.rows} />;
  else if (graphOpen) screen = <Suspense fallback={<main className="entity-page"><h1>Dependency graph</h1><p>Loading graph…</p></main>}><DependencyGraph items={snapshot.data?.data.items} waiting={waiting.data?.data} selected={params.get("item") ?? undefined} error={waiting.error} /></Suspense>;
  else if (passesOpen) screen = <PassesView passes={passHistory.data?.data.rows} error={passHistory.error} more={passHistory.data?.data.more} loadingOlder={passHistory.isFetching} onOlder={() => setHistoryPages(value => value + 1)} />;
  else if (itemOpen && id) screen = <ItemPage key={id} id={id} live={live} paused={paused} row={snapshot.data?.data.items.find(item => item.item_id === id)} baseURL={snapshot.data?.snapshot.vantage_base_url ?? ""} />;
  else if (runOpen && id) screen = <RunPage key={id} id={id} route={route} live={live} paused={paused} />;
  else if (path === "/performance") screen = <PerformanceView route={route} snapshot={snapshot.data} snapshotError={snapshot.error} paused={paused} />;
  else if (kind === "check" && id) screen = <CheckView route={route} paused={paused} />;
  else if (trunk) screen = <TrunkView route={trunk} paused={paused} live={live} snapshot={snapshot.data?.data} />;
  else screen = <main className="home"><h1>Page unavailable</h1><p role="alert">This page is not built yet: {ENTITY_KINDS.includes(kind as EntityKind) && id ? <EntityLink kind={kind as EntityKind} id={id} /> : route}.</p><a href="/">Return to Home</a></main>;
  return <ObservatoryShell route={route} snapshot={snapshot.data} snapshotError={snapshot.error} passes={passes.data?.data} passesError={passes.error} live={live} paused={paused} onPause={onPause} onRefresh={refresh}><RenderTimer id="screen">{(queueOpen || graphOpen) && <DocumentIndexNotice status={waiting.data?.documentIndex} />}{screen}</RenderTimer></ObservatoryShell>;
}
