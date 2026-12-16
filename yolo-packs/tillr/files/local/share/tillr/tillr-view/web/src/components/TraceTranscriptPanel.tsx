import { useEffect, useRef } from "react";
import {
  formatBytesCompact,
  formatEstUSD,
  formatTokensCompact,
  formatTraceDuration,
  type TraceTurnTranscript,
} from "../models/traceTypes";

export interface TraceTranscriptPanelProps {
  turns: TraceTurnTranscript[];
  selectedTurnIndex: number | null;
  selectedToolCallId: string | null;
  onSelectTurn: (turnIndex: number) => void;
}

export function TraceTranscriptPanel({
  turns,
  selectedTurnIndex,
  selectedToolCallId,
  onSelectTurn,
}: TraceTranscriptPanelProps) {
  const activeRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (selectedTurnIndex !== null && activeRef.current && typeof activeRef.current.scrollIntoView === "function") {
      activeRef.current.scrollIntoView({ behavior: "smooth", block: "nearest" });
    }
  }, [selectedTurnIndex, selectedToolCallId]);

  const activeTurn =
    turns.find((t) => t.turn_index === selectedTurnIndex) ?? turns[0] ?? null;

  return (
    <section className="trace-panel" aria-label="Turn transcript and tool inspector">
      <div className="trace-panel__head">
        <h2>Transcript &amp; Tool Inspector</h2>
        {turns.length > 0 ? (
          <div className="trace-turn-nav" role="group" aria-label="Jump to turn">
            {turns.map((t) => (
              <button
                key={t.turn_index}
                type="button"
                className="trace-turn-chip trace-mono"
                data-active={activeTurn?.turn_index === t.turn_index ? "true" : undefined}
                onClick={() => onSelectTurn(t.turn_index)}
              >
                T{t.turn_index}
              </button>
            ))}
          </div>
        ) : null}
      </div>

      {!activeTurn ? (
        <p className="trace-empty">No transcript turns available for this run.</p>
      ) : (
        <div className="trace-transcript" ref={activeRef}>
          <div className="trace-transcript__meta trace-mono">
            <strong>Turn {activeTurn.turn_index}</strong>
            <span
              className="trace-badge"
              data-tone={activeTurn.expensive ? "expensive" : "cheap"}
            >
              {activeTurn.model || "unknown"}
            </span>
            <span>{formatTraceDuration(activeTurn.duration_ms)}</span>
            <span>
              <span className="trace-est-tag">est.</span> {formatEstUSD(activeTurn.est_cost_usd)}
            </span>
            <span className="trace-muted">
              in {formatTokensCompact(activeTurn.input_tokens)} · cache{" "}
              {formatTokensCompact(activeTurn.cache_read)} · out{" "}
              {formatTokensCompact(activeTurn.output_tokens)}
            </span>
          </div>

          {activeTurn.thinking ? (
            <details className="trace-transcript__block">
              <summary>Model reasoning ({formatBytesCompact(activeTurn.thinking.length)})</summary>
              <pre className="trace-pre">{activeTurn.thinking}</pre>
            </details>
          ) : null}

          {activeTurn.text ? (
            <div className="trace-transcript__block">
              <div className="trace-transcript__block-title">Assistant message</div>
              <pre className="trace-pre">{activeTurn.text}</pre>
            </div>
          ) : null}

          {activeTurn.tool_calls.length > 0 ? (
            <div className="trace-transcript__tools">
              <div className="trace-transcript__block-title">
                Tool calls ({activeTurn.tool_calls.length})
              </div>
              {activeTurn.tool_calls.map((tc) => {
                const focused = selectedToolCallId === tc.id;
                return (
                  <div
                    key={tc.id}
                    className="trace-tool-entry"
                    data-focused={focused ? "true" : undefined}
                    data-error={tc.is_error ? "true" : undefined}
                  >
                    <div className="trace-tool-entry__head trace-mono">
                      <strong>{tc.name}</strong>
                      <span>{formatTraceDuration(tc.duration_ms)}</span>
                      <span className="trace-muted">{formatBytesCompact(tc.result_bytes)}</span>
                      {tc.is_error ? (
                        <span className="trace-badge" data-tone="expensive">error</span>
                      ) : null}
                      {tc.truncated ? (
                        <span className="trace-badge" data-tone="neutral">truncated to 16 KB</span>
                      ) : null}
                    </div>
                    {tc.arguments ? (
                      <div className="trace-tool-entry__part">
                        <span className="trace-tool-entry__label">Arguments</span>
                        <pre className="trace-pre">{tc.arguments}</pre>
                      </div>
                    ) : null}
                    {tc.result ? (
                      <div className="trace-tool-entry__part">
                        <span className="trace-tool-entry__label">Output</span>
                        <pre className="trace-pre">{tc.result}</pre>
                      </div>
                    ) : null}
                  </div>
                );
              })}
            </div>
          ) : null}
        </div>
      )}
    </section>
  );
}
