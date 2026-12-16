import { useMemo, useState } from "react";
import {
  formatEstUSD,
  formatTraceDuration,
  type TraceSpendHighlight,
  type TraceSpendRow,
} from "../models/traceTypes";

export interface TraceSpendBreakdownProps {
  modelRows: TraceSpendRow[];
  seatModelRows: TraceSpendRow[];
  highlight: TraceSpendHighlight | null;
  onHighlight: (next: TraceSpendHighlight | null) => void;
}

type SpendTab = "model" | "seat";

function sortByPrice(rows: TraceSpendRow[]): TraceSpendRow[] {
  return [...rows].sort((a, b) => b.price_pct - a.price_pct || b.tokens_pct - a.tokens_pct);
}

function highlightLabel(h: TraceSpendHighlight): string {
  return h.seat ? `${h.seat} × ${h.model}` : h.model;
}

export function TraceSpendBreakdown({
  modelRows,
  seatModelRows,
  highlight,
  onHighlight,
}: TraceSpendBreakdownProps) {
  const [tab, setTab] = useState<SpendTab>("model");
  const rows = useMemo(
    () => sortByPrice(tab === "model" ? modelRows : seatModelRows),
    [tab, modelRows, seatModelRows],
  );

  const rowHighlight = (row: TraceSpendRow): TraceSpendHighlight =>
    tab === "model" ? { seat: null, model: row.model } : { seat: row.seat ?? null, model: row.model };

  const isActive = (row: TraceSpendRow): boolean => {
    if (!highlight) return false;
    const target = rowHighlight(row);
    return highlight.model === target.model && highlight.seat === target.seat;
  };

  const toggleRow = (row: TraceSpendRow) => {
    onHighlight(isActive(row) ? null : rowHighlight(row));
  };

  return (
    <section className="trace-panel trace-spend" aria-label="Spend and leverage breakdown">
      <div className="trace-panel__head">
        <h2>Spend &amp; Leverage Breakdown</h2>
        <div className="trace-spend__tabs" role="group" aria-label="Breakdown grouping">
          <button
            type="button"
            className="trace-dag-btn"
            aria-pressed={tab === "model"}
            data-active={tab === "model" ? "true" : undefined}
            onClick={() => setTab("model")}
          >
            By Model
          </button>
          <button
            type="button"
            className="trace-dag-btn"
            aria-pressed={tab === "seat"}
            data-active={tab === "seat" ? "true" : undefined}
            onClick={() => setTab("seat")}
          >
            By Seat × Model
          </button>
        </div>
      </div>

      {highlight ? (
        <div className="trace-spend__filter">
          <span className="trace-badge" data-tone="neutral">
            Highlighting {highlightLabel(highlight)}
          </span>
          <button
            type="button"
            className="trace-dag-btn"
            aria-label="Clear DAG highlight"
            onClick={() => onHighlight(null)}
          >
            ×
          </button>
        </div>
      ) : null}

      {rows.length === 0 ? (
        <p className="trace-empty-inline">No model usage recorded.</p>
      ) : (
        <div className="trace-spend__scroll">
          <table className="trace-spend-table">
            <thead>
              <tr>
                <th scope="col">{tab === "model" ? "Model" : "Seat / Model"}</th>
                <th scope="col" className="trace-spend-table__num">Cost</th>
                <th scope="col" className="trace-spend-table__num">Runs</th>
                <th scope="col" className="trace-spend-table__num">Wall</th>
                <th scope="col">% Price</th>
                <th scope="col">% Tokens</th>
                <th scope="col">% Work</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => {
                const active = isActive(row);
                const label = tab === "model" ? row.model : `${row.seat ?? "unrecorded"} · ${row.model}`;
                return (
                  <tr
                    key={`${row.seat ?? ""}\u0000${row.model}`}
                    className="trace-spend-row"
                    data-active={active ? "true" : undefined}
                    data-tone={row.expensive ? "expensive" : "cheap"}
                    onClick={() => toggleRow(row)}
                  >
                    <td className="trace-spend-table__label">
                      <button
                        type="button"
                        className="trace-spend-row__button trace-mono"
                        aria-pressed={active}
                      >
                        {label}
                      </button>
                    </td>
                    <td className="trace-spend-table__num trace-mono">{formatEstUSD(row.est_cost_usd)}</td>
                    <td className="trace-spend-table__num trace-mono">{row.runs}</td>
                    <td className="trace-spend-table__num trace-mono">{formatTraceDuration(row.wall_ms)}</td>
                    <td><MiniBar kind="price" pct={row.price_pct} /></td>
                    <td><MiniBar kind="tokens" pct={row.tokens_pct} /></td>
                    <td><MiniBar kind="work" pct={row.work_pct} /></td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function MiniBar({ kind, pct }: { kind: "price" | "tokens" | "work"; pct: number }) {
  const clamped = Math.min(100, Math.max(0, pct));
  return (
    <span className="trace-spend-bar" data-kind={kind}>
      <span className="trace-spend-bar__track">
        <span className="trace-spend-bar__fill" style={{ width: `${clamped}%` }} />
      </span>
      <span className="trace-spend-bar__value trace-mono">{clamped.toFixed(1)}%</span>
    </span>
  );
}
