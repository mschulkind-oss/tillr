import { useMemo, useState } from "react";
import {
  formatTraceDuration,
  type TraceRunDetailData,
  type TraceSpan,
  type TraceTimeBreakdown as TraceTimeBreakdownData,
} from "../models/traceTypes";

export interface TraceTimeBreakdownProps {
  run: TraceRunDetailData;
  timeBreakdown: TraceTimeBreakdownData;
  spans: TraceSpan[];
}

const TOP_TOOLS_LIMIT = 6;

interface ToolTotal {
  name: string;
  count: number;
  durationMs: number;
}

/** Sums tool-call span durations per tool name, longest total first. */
function topToolTotals(spans: TraceSpan[]): ToolTotal[] {
  const byName = new Map<string, ToolTotal>();
  for (const span of spans) {
    if (span.kind !== "tool_call") continue;
    const total = byName.get(span.name) ?? { name: span.name, count: 0, durationMs: 0 };
    total.count += 1;
    total.durationMs += span.duration_ms;
    byName.set(span.name, total);
  }
  return [...byName.values()].sort((a, b) => b.durationMs - a.durationMs || a.name.localeCompare(b.name));
}

export function TraceTimeBreakdown({ run, timeBreakdown, spans }: TraceTimeBreakdownProps) {
  const [showAllTools, setShowAllTools] = useState(false);
  const tools = useMemo(() => topToolTotals(spans), [spans]);
  const visibleTools = showAllTools ? tools : tools.slice(0, TOP_TOOLS_LIMIT);

  const wallDenom = Math.max(timeBreakdown.total_wall_ms, 1);
  const thinkPct = Math.min(100, (timeBreakdown.model_think_ms / wallDenom) * 100);
  const toolPct = Math.min(100 - thinkPct, (timeBreakdown.tool_wait_ms / wallDenom) * 100);
  const overheadPct = Math.max(0, 100 - thinkPct - toolPct);

  return (
    <section className="trace-panel trace-time-breakdown" aria-label="Time and tool breakdown">
      <div className="trace-time-breakdown__run">
        <h2>Time &amp; Tool Breakdown</h2>
        <span className="trace-mono trace-time-breakdown__run-id">{run.run_id}</span>
        <span className="trace-badge" data-tone="neutral">{run.stage}</span>
        {run.model ? (
          <span className="trace-badge" data-tone={run.expensive ? "expensive" : "cheap"}>
            {run.model}
          </span>
        ) : null}
        <span className="trace-muted trace-mono">
          Wall {formatTraceDuration(timeBreakdown.total_wall_ms)}
        </span>
      </div>

      <div
        className="trace-time-bar"
        role="img"
        aria-label="Wall time split between model thinking, tool wait, and overhead"
      >
        <span className="trace-time-bar__seg" data-kind="model" style={{ width: `${thinkPct}%` }} />
        <span className="trace-time-bar__seg" data-kind="tool" style={{ width: `${toolPct}%` }} />
        <span className="trace-time-bar__seg" data-kind="overhead" style={{ width: `${overheadPct}%` }} />
      </div>

      <div className="trace-time-summary-grid">
        <div className="trace-time-summary-cell" data-kind="model">
          <span className="trace-time-summary-cell__label">Model think</span>
          <span className="trace-mono trace-time-summary-cell__value">
            {formatTraceDuration(timeBreakdown.model_think_ms)} ({thinkPct.toFixed(0)}%)
          </span>
        </div>
        <div className="trace-time-summary-cell" data-kind="tool">
          <span className="trace-time-summary-cell__label">Tool exec</span>
          <span className="trace-mono trace-time-summary-cell__value">
            {formatTraceDuration(timeBreakdown.tool_wait_ms)} ({toolPct.toFixed(0)}%)
          </span>
        </div>
        <div className="trace-time-summary-cell" data-kind="overhead">
          <span className="trace-time-summary-cell__label">Overhead</span>
          <span className="trace-mono trace-time-summary-cell__value">
            {formatTraceDuration(timeBreakdown.overhead_ms)} ({overheadPct.toFixed(0)}%)
          </span>
        </div>
      </div>

      <div className="trace-top-tools">
        <h3>Top tools</h3>
        {tools.length === 0 ? (
          <p className="trace-empty">No tool calls recorded in this run log.</p>
        ) : (
          <>
            <ul className="trace-top-tools__list">
              {visibleTools.map((tool) => (
                <li key={tool.name} className="trace-top-tools__row">
                  <span className="trace-mono trace-top-tools__name">{tool.name}</span>
                  <span className="trace-muted trace-mono">×{tool.count}</span>
                  <span className="trace-mono trace-top-tools__dur">
                    {formatTraceDuration(tool.durationMs)}
                  </span>
                </li>
              ))}
            </ul>
            {tools.length > TOP_TOOLS_LIMIT ? (
              <button
                type="button"
                className="trace-dag-btn"
                aria-expanded={showAllTools}
                onClick={() => setShowAllTools((v) => !v)}
              >
                {showAllTools ? "Show top 6" : `Show all ${tools.length}`}
              </button>
            ) : null}
          </>
        )}
      </div>
    </section>
  );
}
