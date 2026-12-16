import {
  formatEstUSD,
  formatTraceDuration,
  type TraceSpan,
} from "../models/traceTypes";

export interface TraceWaterfallProps {
  spans: TraceSpan[];
  selectedSpanId: string | null;
  selectedTurnIndex: number | null;
  onSelectSpan: (span: TraceSpan) => void;
}

export function TraceWaterfall({
  spans,
  selectedSpanId,
  selectedTurnIndex,
  onSelectSpan,
}: TraceWaterfallProps) {
  const maxAxisMS = Math.max(
    ...spans.map((s) => s.offset_ms + s.duration_ms),
    1,
  );

  return (
    <section className="trace-panel" aria-label="Turn and tool waterfall">
      <div className="trace-panel__head">
        <h2>Turn &amp; Tool Waterfall</h2>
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
