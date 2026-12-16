import {
  formatEstUSD,
  formatTraceDuration,
  type TraceSpan,
  type TraceTimeBreakdown,
} from "../models/traceTypes";

export interface TraceWaterfallProps {
  timeBreakdown: TraceTimeBreakdown;
  spans: TraceSpan[];
  selectedSpanId: string | null;
  selectedTurnIndex: number | null;
  onSelectSpan: (span: TraceSpan) => void;
}

export function TraceWaterfall({
  timeBreakdown,
  spans,
  selectedSpanId,
  selectedTurnIndex,
  onSelectSpan,
}: TraceWaterfallProps) {
  const maxAxisMS = Math.max(
    timeBreakdown.total_wall_ms,
    ...spans.map((s) => s.offset_ms + s.duration_ms),
    1,
  );

  const wallDenom = Math.max(timeBreakdown.total_wall_ms, 1);
  const thinkPct = Math.min(100, (timeBreakdown.model_think_ms / wallDenom) * 100);
  const toolPct = Math.min(100 - thinkPct, (timeBreakdown.tool_wait_ms / wallDenom) * 100);
  const overheadPct = Math.max(0, 100 - thinkPct - toolPct);

  return (
    <section className="trace-panel" aria-label="Time and tool waterfall">
      <div className="trace-panel__head">
        <h2>Time &amp; Tool Waterfall</h2>
        <div className="trace-time-summary trace-mono">
          <span>Wall {formatTraceDuration(timeBreakdown.total_wall_ms)}</span>
          <span className="trace-time-chip" data-kind="model">
            Model {formatTraceDuration(timeBreakdown.model_think_ms)} ({thinkPct.toFixed(0)}%)
          </span>
          <span className="trace-time-chip" data-kind="tool">
            Tool {formatTraceDuration(timeBreakdown.tool_wait_ms)} ({toolPct.toFixed(0)}%)
          </span>
          <span className="trace-time-chip" data-kind="overhead">
            Overhead {formatTraceDuration(timeBreakdown.overhead_ms)} ({overheadPct.toFixed(0)}%)
          </span>
        </div>
      </div>

      <div className="trace-time-bar" role="img" aria-label="Wall time split between model thinking, tool wait, and overhead">
        <span className="trace-time-bar__seg" data-kind="model" style={{ width: `${thinkPct}%` }} />
        <span className="trace-time-bar__seg" data-kind="tool" style={{ width: `${toolPct}%` }} />
        <span className="trace-time-bar__seg" data-kind="overhead" style={{ width: `${overheadPct}%` }} />
      </div>

      {spans.length === 0 ? (
        <p className="trace-empty">No turn or tool spans recorded in this run log.</p>
      ) : (
        <div className="trace-waterfall">
          <div className="trace-waterfall__axis trace-mono">
            <span>Span</span>
            <div className="trace-waterfall__ticks">
              <span>0s</span>
              <span>{formatTraceDuration(maxAxisMS * 0.25)}</span>
              <span>{formatTraceDuration(maxAxisMS * 0.5)}</span>
              <span>{formatTraceDuration(maxAxisMS * 0.75)}</span>
              <span>{formatTraceDuration(maxAxisMS)}</span>
            </div>
            <span>Duration</span>
          </div>
          <ul className="trace-waterfall__rows">
            {spans.map((span) => {
              const leftPct = Math.min(98, (span.offset_ms / maxAxisMS) * 100);
              const widthPct = Math.max(0.8, Math.min(100 - leftPct, (span.duration_ms / maxAxisMS) * 100));
              const isSelected =
                span.id === selectedSpanId ||
                (selectedSpanId === null && span.kind === "llm_turn" && span.turn_index === selectedTurnIndex);
              return (
                <li key={span.id}>
                  <button
                    type="button"
                    className="trace-waterfall__row"
                    data-kind={span.kind}
                    data-slowest={span.is_slowest ? "true" : undefined}
                    data-error={span.is_error ? "true" : undefined}
                    data-selected={isSelected ? "true" : undefined}
                    onClick={() => onSelectSpan(span)}
                  >
                    <span className="trace-waterfall__label" title={span.label}>
                      <span className="trace-waterfall__kind">
                        {span.kind === "llm_turn" ? "LLM" : "TOOL"}
                      </span>
                      <span className="trace-waterfall__name">{span.label}</span>
                      {span.is_slowest ? (
                        <span className="trace-badge" data-tone="expensive">slowest</span>
                      ) : null}
                      {span.is_error ? (
                        <span className="trace-badge" data-tone="expensive">error</span>
                      ) : null}
                    </span>
                    <span className="trace-waterfall__track">
                      <span
                        className="trace-waterfall__bar"
                        data-kind={span.kind}
                        data-expensive={span.expensive ? "true" : undefined}
                        data-slowest={span.is_slowest ? "true" : undefined}
                        data-error={span.is_error ? "true" : undefined}
                        style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
                      />
                    </span>
                    <span className="trace-waterfall__dur trace-mono">
                      {formatTraceDuration(span.duration_ms)}
                      {span.kind === "llm_turn" && span.est_cost_usd ? (
                        <span className="trace-muted"> · {formatEstUSD(span.est_cost_usd)}</span>
                      ) : null}
                    </span>
                  </button>
                </li>
              );
            })}
          </ul>
        </div>
      )}
    </section>
  );
}
