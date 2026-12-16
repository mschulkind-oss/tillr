import {
  formatEstUSD,
  formatTokensCompact,
  formatTraceDuration,
  type TraceItemRow,
  type TraceModelBreakdown,
  type TraceSeatBreakdown,
} from "../models/traceTypes";

export interface TraceSpendStripProps {
  item: TraceItemRow;
  models: TraceModelBreakdown[];
  seats: TraceSeatBreakdown[];
}

export function TraceSpendStrip({ item, models, seats }: TraceSpendStripProps) {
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

      <div className="trace-breakdowns">
        <div className="trace-breakdown">
          <div className="trace-breakdown__head">
            <span>By Model</span>
            <span className="trace-breakdown__hint">API-equiv est. share</span>
          </div>
          {models.length === 0 ? (
            <p className="trace-empty-inline">No model usage recorded.</p>
          ) : (
            <>
              <div className="trace-bar" role="img" aria-label="Cost breakdown by model">
                {models.map((m) => (
                  <span
                    key={m.model}
                    className="trace-bar__seg"
                    data-tone={m.expensive ? "expensive" : "cheap"}
                    style={{ width: `${Math.max(m.cost_share, 2)}%` }}
                    title={`${m.model}: ${formatEstUSD(m.est_cost_usd)} est. (${m.cost_share.toFixed(1)}%)`}
                  />
                ))}
              </div>
              <ul className="trace-breakdown__legend">
                {models.map((m) => (
                  <li key={m.model}>
                    <span className="trace-dot" data-tone={m.expensive ? "expensive" : "cheap"} />
                    <span className="trace-mono">{m.model}</span>
                    <span className="trace-mono trace-muted">
                      {formatEstUSD(m.est_cost_usd)} est. ({m.cost_share.toFixed(1)}%) · {formatTokensCompact(m.total_tokens)} tok
                    </span>
                  </li>
                ))}
              </ul>
            </>
          )}
        </div>

        <div className="trace-breakdown">
          <div className="trace-breakdown__head">
            <span>By Seat / Stage</span>
            <span className="trace-breakdown__hint">Where spend landed</span>
          </div>
          {seats.length === 0 ? (
            <p className="trace-empty-inline">No seat breakdown recorded.</p>
          ) : (
            <>
              <div className="trace-bar" role="img" aria-label="Cost breakdown by seat">
                {seats.map((s, idx) => (
                  <span
                    key={s.seat}
                    className="trace-bar__seg"
                    data-seat-idx={idx % 4}
                    style={{ width: `${Math.max(s.cost_share, 2)}%` }}
                    title={`${s.seat}: ${formatEstUSD(s.est_cost_usd)} est. (${s.cost_share.toFixed(1)}%)`}
                  />
                ))}
              </div>
              <ul className="trace-breakdown__legend">
                {seats.map((s, idx) => (
                  <li key={s.seat}>
                    <span className="trace-dot" data-seat-idx={idx % 4} />
                    <span className="trace-mono">{s.seat}</span>
                    <span className="trace-mono trace-muted">
                      {formatEstUSD(s.est_cost_usd)} est. ({s.cost_share.toFixed(1)}%) · {s.runs} {s.runs === 1 ? "run" : "runs"} · {formatTraceDuration(s.wall_ms)}
                    </span>
                  </li>
                ))}
              </ul>
            </>
          )}
        </div>
      </div>
    </section>
  );
}
