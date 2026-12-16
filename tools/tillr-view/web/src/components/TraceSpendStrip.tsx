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
      <div className="trace-strip__header">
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
      </div>

      <dl className="trace-metrics">
        <div className="trace-metric">
          <dt>
            Est. API-Equiv Cost <span className="trace-est-tag">est.</span>
          </dt>
          <dd className="trace-mono">{formatEstUSD(item.est_cost_usd)}</dd>
        </div>
        <div className="trace-metric">
          <dt>Expensive Model Share</dt>
          <dd className="trace-mono" data-tone={highExpensive ? "expensive" : "cheap"}>
            {item.expensive_cost_share.toFixed(1)}%
            <span className="trace-metric__sub">
              ({formatEstUSD(item.expensive_cost_usd)} est.)
            </span>
          </dd>
        </div>
        <div className="trace-metric">
          <dt>Total Wall Time</dt>
          <dd className="trace-mono">{formatTraceDuration(item.wall_ms)}</dd>
        </div>
        <div className="trace-metric">
          <dt>Total Turns</dt>
          <dd className="trace-mono">{item.turns.toLocaleString()}</dd>
        </div>
        <div className="trace-metric">
          <dt>Cache Hit Rate</dt>
          <dd className="trace-mono">
            {item.cache_hit_rate.toFixed(1)}%
            <span className="trace-metric__sub">
              ({formatTokensCompact(item.total_tokens)} tok)
            </span>
          </dd>
        </div>
      </dl>
    </section>
  );
}
