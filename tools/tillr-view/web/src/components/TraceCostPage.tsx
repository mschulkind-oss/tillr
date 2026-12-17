import { useEffect, useMemo, useState } from "react";
import { navigate } from "../models/route";
import {
  useTraceItemQuery,
  useTraceItemsQuery,
  useTraceRunQuery,
} from "../models/queries";
import {
  formatEstUSD,
  formatTraceDuration,
  type TraceSortKey,
  type TraceSpan,
  type TraceSpendHighlight,
} from "../models/traceTypes";
import { TraceContextManifest } from "./TraceContextManifest";
import { TraceCostCharts } from "./TraceCostCharts";
import { TraceExecutionDag } from "./TraceExecutionDag";
import { TraceItemPicker } from "./TraceItemPicker";
import { TraceSpendBreakdown } from "./TraceSpendBreakdown";
import { TraceSpendStrip } from "./TraceSpendStrip";
import { TraceSplitBanner } from "./TraceSplitBanner";
import { TraceTimeBreakdown } from "./TraceTimeBreakdown";
import { TraceTranscriptPanel } from "./TraceTranscriptPanel";
import { TraceWaterfall } from "./TraceWaterfall";

export interface TraceCostPageProps {
  itemId?: string;
  live: boolean;
  paused: boolean;
}

export function TraceCostPage({ itemId, live, paused }: TraceCostPageProps) {
  const [sort, setSort] = useState<TraceSortKey>("cost");
  const [query, setQuery] = useState("");
  const [selectedRunId, setSelectedRunId] = useState<string | null>(null);
  const [selectedTurnIndex, setSelectedTurnIndex] = useState<number | null>(null);
  const [selectedSpanId, setSelectedSpanId] = useState<string | null>(null);
  const [selectedToolCallId, setSelectedToolCallId] = useState<string | null>(null);
  const [spendHighlight, setSpendHighlight] = useState<TraceSpendHighlight | null>(null);
  const [pickerOpen, setPickerOpen] = useState(!itemId);

  const itemsQuery = useTraceItemsQuery(sort, query, live, paused, true);
  const items = itemsQuery.data?.data.items ?? [];
  const totalCount = itemsQuery.data?.data.total_count ?? 0;

  const activeItemId = itemId || items[0]?.item_id || null;

  // The picker is shown on bare /trace and collapsed once an item is selected.
  useEffect(() => {
    setPickerOpen(!itemId);
  }, [itemId]);

  const itemQuery = useTraceItemQuery(activeItemId, live, paused);
  const detail = itemQuery.data?.data;

  // Auto-select the highest-cost DAG node with a run_id when the item changes.
  const defaultRunId = useMemo(() => {
    const nodes = detail?.dag.nodes ?? [];
    const withRun = nodes.filter((n) => Boolean(n.run_id));
    if (withRun.length === 0) return null;
    const sorted = [...withRun].sort((a, b) => b.est_cost_usd - a.est_cost_usd || b.wall_ms - a.wall_ms);
    return sorted[0].run_id;
  }, [detail]);

  useEffect(() => {
    setSpendHighlight(null);
    setSelectedRunId(defaultRunId);
    setSelectedTurnIndex(null);
    setSelectedSpanId(null);
    setSelectedToolCallId(null);
  }, [activeItemId, defaultRunId]);

  const effectiveRunId = selectedRunId ?? defaultRunId;
  const runQuery = useTraceRunQuery(effectiveRunId, live, paused);
  const runDetail = runQuery.data?.data;

  const handleSelectItem = (nextId: string) => {
    setPickerOpen(false);
    navigate(`/trace/${encodeURIComponent(nextId)}`);
  };

  const handleSelectRun = (runId: string) => {
    setSelectedRunId(runId);
    setSelectedTurnIndex(null);
    setSelectedSpanId(null);
    setSelectedToolCallId(null);
  };

  const handleSelectSpan = (span: TraceSpan) => {
    setSelectedSpanId(span.id);
    setSelectedTurnIndex(span.turn_index);
    if (span.kind === "tool_call" && span.id.startsWith("tool-")) {
      setSelectedToolCallId(span.id.slice("tool-".length));
    } else {
      setSelectedToolCallId(null);
    }
  };

  const handleJumpToTurn = (turnIndex: number) => {
    setSelectedTurnIndex(turnIndex);
    setSelectedSpanId(`turn-${turnIndex}`);
    setSelectedToolCallId(null);
  };

  return (
    <main className="trace-page" data-picker={pickerOpen ? "shown" : "hidden"}>
      {pickerOpen ? (
        <TraceItemPicker
          items={items}
          totalCount={totalCount}
          selectedItemId={activeItemId}
          sort={sort}
          query={query}
          loading={itemsQuery.isPending}
          error={itemsQuery.error}
          onSelect={handleSelectItem}
          onSortChange={setSort}
          onQueryChange={setQuery}
        />
      ) : null}

      <div className="trace-workspace">
        <div className="trace-toolbar">
          <button
            type="button"
            className="trace-pill-btn trace-picker-toggle"
            aria-expanded={pickerOpen}
            aria-controls="trace-item-picker"
            data-active={pickerOpen ? "true" : undefined}
            onClick={() => setPickerOpen((open) => !open)}
          >
            Items
          </button>
        </div>
        {!activeItemId ? (
          <section className="trace-panel">
            <h1>Trace &amp; Cost</h1>
            <p className="trace-empty">
              {itemsQuery.isPending
                ? "Loading items with recorded runs…"
                : "No items with runs are recorded in this store yet."}
            </p>
          </section>
        ) : itemQuery.error ? (
          <section className="trace-panel">
            <h1>Trace &amp; Cost</h1>
            <p role="alert" className="trace-empty">
              Could not load item {activeItemId}: {itemQuery.error.message}
            </p>
          </section>
        ) : !detail ? (
          <section className="trace-panel">
            <h1>{activeItemId}</h1>
            <p className="trace-empty">Loading item trace and spend breakdown…</p>
          </section>
        ) : (
          <>
            <TraceSpendStrip item={detail.item} />

            <div className="trace-summary-band">
              <div className="trace-summary-band__main">
                <TraceSpendBreakdown
                  modelRows={detail.model_summary}
                  seatModelRows={detail.seat_model_summary}
                  highlight={spendHighlight}
                  onHighlight={setSpendHighlight}
                />
                <TraceSplitBanner
                  splitInfo={detail.split_info}
                  onSelectItem={handleSelectItem}
                />
              </div>
              {runDetail ? (
                <TraceTimeBreakdown
                  timeBreakdown={runDetail.time_breakdown}
                  spans={runDetail.spans}
                />
              ) : null}
            </div>

            <TraceExecutionDag
              dag={detail.dag}
              spendHighlight={spendHighlight}
              selectedRunId={effectiveRunId}
              onSelectRun={handleSelectRun}
            />

            {effectiveRunId ? (
              <div className="trace-drilldown">
                <div className="trace-drilldown__bar">
                  <div className="trace-drilldown__run-line">
                    <strong>Run drill-down:</strong>{" "}
                    <a className="trace-mono" href={`/run/${encodeURIComponent(effectiveRunId)}`}>
                      {effectiveRunId}
                    </a>
                    {runDetail ? (
                      <>
                        <span className="trace-badge" data-tone="neutral">{runDetail.stage}</span>
                        {runDetail.model ? (
                          <span
                            className="trace-badge"
                            data-tone={runDetail.expensive ? "expensive" : "cheap"}
                          >
                            {runDetail.model}
                          </span>
                        ) : null}
                      </>
                    ) : null}
                    {detail.dag.nodes.filter((n) => Boolean(n.run_id)).length > 1 ? (
                      <label className="trace-drilldown__select">
                        <span>Node:</span>
                        <select
                          value={effectiveRunId}
                          onChange={(e) => handleSelectRun(e.target.value)}
                        >
                          {detail.dag.nodes
                            .filter((n) => Boolean(n.run_id))
                            .map((n) => (
                              <option key={n.id} value={n.run_id}>
                                a{n.attempt} · {n.stage} ({n.model || n.backend}) · {formatEstUSD(n.est_cost_usd)} est.
                              </option>
                            ))}
                        </select>
                      </label>
                    ) : null}
                  </div>
                  {runDetail ? (
                    <div className="trace-drilldown__run-meta trace-mono">
                      <span>{runDetail.seat}</span>
                      <span>{runDetail.backend}</span>
                      <span>{runDetail.status}</span>
                      <span>{formatTraceDuration(runDetail.finished_at_ms - runDetail.started_at_ms)}</span>
                      {detail.dag.nodes.find((n) => n.run_id === effectiveRunId) ? (
                        <span>
                          {formatEstUSD(
                            detail.dag.nodes.find((n) => n.run_id === effectiveRunId)?.est_cost_usd ?? 0,
                          )} est.
                        </span>
                      ) : null}
                    </div>
                  ) : null}
                </div>

                {runQuery.error ? (
                  <section className="trace-panel">
                    <p role="alert" className="trace-empty">
                      Could not load run trace: {runQuery.error.message}
                    </p>
                  </section>
                ) : !runDetail ? (
                  <section className="trace-panel">
                    <p className="trace-empty">Parsing run log and turn waterfall…</p>
                  </section>
                ) : (
                  <>
                    {runDetail.log_status !== "present" ? (
                      <div className="trace-log-notice" role="status">
                        <strong>Log {runDetail.log_status}:</strong>{" "}
                        {runDetail.log_note || "Detailed turn/tool spans are unavailable for this run."}
                      </div>
                    ) : null}

                    <TraceWaterfall
                      spans={runDetail.spans}
                      selectedSpanId={selectedSpanId}
                      selectedTurnIndex={selectedTurnIndex}
                      onSelectSpan={handleSelectSpan}
                    />

                    <TraceCostCharts
                      series={runDetail.series}
                      selectedTurnIndex={selectedTurnIndex}
                      onSelectTurn={handleJumpToTurn}
                    />

                    <TraceContextManifest
                      reads={runDetail.context_reads}
                      onJumpToTurn={handleJumpToTurn}
                    />

                    <TraceTranscriptPanel
                      turns={runDetail.turns}
                      selectedTurnIndex={selectedTurnIndex}
                      selectedToolCallId={selectedToolCallId}
                      onSelectTurn={handleJumpToTurn}
                    />
                  </>
                )}
              </div>
            ) : null}
          </>
        )}
      </div>
    </main>
  );
}
