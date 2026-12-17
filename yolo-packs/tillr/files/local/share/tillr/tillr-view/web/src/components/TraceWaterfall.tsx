import { useMemo, useState } from "react";
import {
  formatEstUSD,
  formatTokensCompact,
  formatTraceDuration,
  type TraceSpan,
} from "../models/traceTypes";

export interface TraceWaterfallProps {
  spans: TraceSpan[];
  selectedSpanId: string | null;
  selectedTurnIndex: number | null;
  onSelectSpan: (span: TraceSpan) => void;
}

type TurnSort = "timeline" | "slowest" | "expensive";

const SORT_LABELS: Record<TurnSort, string> = {
  timeline: "Timeline",
  slowest: "Slowest",
  expensive: "Most expensive",
};

export function TraceWaterfall({
  spans,
  selectedSpanId,
  selectedTurnIndex,
  onSelectSpan,
}: TraceWaterfallProps) {
  const [sort, setSort] = useState<TurnSort>("timeline");

  const maxAxisMS = Math.max(...spans.map((s) => s.offset_ms + s.duration_ms), 1);

  const turns = useMemo(
    () => spans.filter((s) => s.kind === "llm_turn"),
    [spans],
  );

  const toolsByTurn = useMemo(() => {
    const byTurn = new Map<number, TraceSpan[]>();
    for (const span of spans) {
      if (span.kind !== "tool_call") continue;
      const list = byTurn.get(span.turn_index) ?? [];
      list.push(span);
      byTurn.set(span.turn_index, list);
    }
    return byTurn;
  }, [spans]);

  const sortedTurns = useMemo(() => {
    const list = [...turns];
    if (sort === "slowest") list.sort((a, b) => b.duration_ms - a.duration_ms);
    if (sort === "expensive") list.sort((a, b) => (b.est_cost_usd ?? 0) - (a.est_cost_usd ?? 0));
    return list;
  }, [turns, sort]);

  const isSelected = (span: TraceSpan): boolean =>
    span.id === selectedSpanId ||
    (selectedSpanId === null && span.kind === "llm_turn" && span.turn_index === selectedTurnIndex);

  return (
    <section className="trace-panel" aria-label="Turn and tool activity">
      <div className="trace-panel__head">
        <h2>Turn &amp; Tool Activity</h2>
        <div className="trace-spend__tabs" role="group" aria-label="Turn sort order">
          {(Object.keys(SORT_LABELS) as TurnSort[]).map((key) => (
            <button
              key={key}
              type="button"
              className="trace-dag-btn"
              aria-pressed={sort === key}
              data-active={sort === key ? "true" : undefined}
              onClick={() => setSort(key)}
            >
              {SORT_LABELS[key]}
            </button>
          ))}
        </div>
      </div>

      {spans.length === 0 ? (
        <p className="trace-empty">No turn or tool spans recorded in this run log.</p>
      ) : (
        <>
          <div className="trace-activity" aria-label="Activity strip">
            <div className="trace-activity__track trace-activity__track--turns">
              {spans
                .filter((s) => s.kind === "llm_turn")
                .map((span) => (
                  <ActivitySegment
                    key={span.id}
                    span={span}
                    maxAxisMS={maxAxisMS}
                    selected={isSelected(span)}
                    onSelectSpan={onSelectSpan}
                  />
                ))}
            </div>
            <div className="trace-activity__track trace-activity__track--tools">
              {spans
                .filter((s) => s.kind === "tool_call")
                .map((span) => (
                  <ActivitySegment
                    key={span.id}
                    span={span}
                    maxAxisMS={maxAxisMS}
                    selected={isSelected(span)}
                    onSelectSpan={onSelectSpan}
                  />
                ))}
            </div>
            <div className="trace-activity__axis trace-mono">
              <span>0s</span>
              <span>{formatTraceDuration(maxAxisMS)}</span>
            </div>
          </div>

          <div className="trace-turn-table-wrap">
            <table className="trace-turn-table">
              <thead>
                <tr>
                  <th scope="col">Turn</th>
                  <th scope="col">Model</th>
                  <th scope="col" className="trace-spend-table__num">Start</th>
                  <th scope="col" className="trace-spend-table__num">Duration</th>
                  <th scope="col">Tools</th>
                  <th scope="col" className="trace-spend-table__num">Tokens in / out</th>
                  <th scope="col" className="trace-spend-table__num">Cost</th>
                </tr>
              </thead>
              <tbody>
                {sortedTurns.map((turn) => {
                  const tools = toolsByTurn.get(turn.turn_index) ?? [];
                  return (
                    <tr
                      key={turn.id}
                      data-kind="llm_turn"
                      data-slowest={turn.is_slowest ? "true" : undefined}
                      data-selected={isSelected(turn) ? "true" : undefined}
                      onClick={() => onSelectSpan(turn)}
                    >
                      <td>
                        <button type="button" className="trace-turn-table__turn trace-mono">
                          {turn.turn_index}
                        </button>
                        {turn.is_slowest ? (
                          <span className="trace-badge" data-tone="expensive">slowest</span>
                        ) : null}
                      </td>
                      <td className="trace-mono">{turn.model ?? "—"}</td>
                      <td className="trace-spend-table__num trace-mono">
                        {formatTraceDuration(turn.offset_ms)}
                      </td>
                      <td className="trace-spend-table__num trace-mono">
                        {formatTraceDuration(turn.duration_ms)}
                      </td>
                      <td className="trace-turn-table__tools">
                        {tools.length === 0
                          ? <span className="trace-muted">none</span>
                          : tools.map((tool) => (
                              <span
                                key={tool.id}
                                className="trace-mono"
                                data-error={tool.is_error ? "true" : undefined}
                                title={tool.label}
                              >
                                {tool.name} {formatTraceDuration(tool.duration_ms)}
                              </span>
                            ))}
                      </td>
                      <td className="trace-spend-table__num trace-mono">
                        {formatTokensCompact(turn.input_tokens ?? 0)} / {formatTokensCompact(turn.output_tokens ?? 0)}
                      </td>
                      <td className="trace-spend-table__num trace-mono">
                        {turn.est_cost_usd ? formatEstUSD(turn.est_cost_usd) : "—"}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  );
}

interface ActivitySegmentProps {
  span: TraceSpan;
  maxAxisMS: number;
  selected: boolean;
  onSelectSpan: (span: TraceSpan) => void;
}

function ActivitySegment({ span, maxAxisMS, selected, onSelectSpan }: ActivitySegmentProps) {
  const leftPct = Math.min(99, (span.offset_ms / maxAxisMS) * 100);
  const widthPct = Math.max(0.6, Math.min(100 - leftPct, (span.duration_ms / maxAxisMS) * 100));
  return (
    <button
      type="button"
      className="trace-activity__seg"
      aria-label={span.label}
      title={`${span.label} · ${formatTraceDuration(span.duration_ms)}`}
      data-kind={span.kind}
      data-expensive={span.expensive ? "true" : undefined}
      data-slowest={span.is_slowest ? "true" : undefined}
      data-error={span.is_error ? "true" : undefined}
      data-selected={selected ? "true" : undefined}
      style={{ left: `${leftPct}%`, width: `${widthPct}%` }}
      onClick={() => onSelectSpan(span)}
    />
  );
}
