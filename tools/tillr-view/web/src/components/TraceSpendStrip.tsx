import {
  formatEstUSD,
  formatTokensCompact,
  formatTraceDuration,
  type TraceItemRow,
} from "../models/traceTypes";

export interface TraceSpendStripProps {
  item: TraceItemRow;
}

export function TraceSpendStrip({ item }: TraceSpendStripProps) {
  const highExpensive = item.expensive_cost_share >= 50;

  return (
    <section className="trace-strip" aria-label="Spend and model attribution">
      <div className="trace-strip__identity">
        <h1>{item.title || item.item_id}</h1>
        <div className="trace-strip__sub">
          <a className="trace-mono" href={`/item/${encodeURIComponent(item.item_id)}`}>
            {item.item_id}
          </a>
          <span className="trace-badge" data-tone="neutral">{item.state}</span>
          <span>{item.run_count} {item.run_count === 1 ? "run" : "runs"}</span>
        </div>
      </div>
      <p className="trace-strip__meta trace-mono">
        <span>
          Est. API-equiv <strong>{formatEstUSD(item.est_cost_usd)}</strong>
        </span>
        <span data-tone={highExpensive ? "expensive" : "cheap"}>
          Expensive {item.expensive_cost_share.toFixed(1)}% ({formatEstUSD(item.expensive_cost_usd)})
        </span>
        <span>Wall {formatTraceDuration(item.wall_ms)}</span>
        <span>{item.turns.toLocaleString()} turns</span>
        <span>
          Cache {item.cache_hit_rate.toFixed(1)}% ({formatTokensCompact(item.total_tokens)} tok)
        </span>
      </p>
    </section>
  );
}
