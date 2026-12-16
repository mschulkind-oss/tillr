import {
  Area,
  AreaChart,
  CartesianGrid,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";
import {
  formatEstUSD,
  formatTokensCompact,
  type TraceTurnSeriesPoint,
} from "../models/traceTypes";

export interface TraceCostChartsProps {
  series: TraceTurnSeriesPoint[];
  selectedTurnIndex: number | null;
  onSelectTurn: (turnIndex: number) => void;
}

export function TraceCostCharts({
  series,
  selectedTurnIndex,
  onSelectTurn,
}: TraceCostChartsProps) {
  const handleChartClick = (state: { activeLabel?: string | number } | null | undefined) => {
    if (!state || state.activeLabel === undefined) return;
    const idx = Number(state.activeLabel);
    if (Number.isInteger(idx) && idx > 0) {
      onSelectTurn(idx);
    }
  };

  return (
    <section className="trace-panel" aria-label="Context window and cumulative cost over time">
      <div className="trace-panel__head">
        <h2>Context &amp; Cost Over Time</h2>
        <span className="trace-panel__meta">
          Synchronized across {series.length} {series.length === 1 ? "turn" : "turns"} · click any turn to jump to transcript
          {selectedTurnIndex ? ` · viewing T${selectedTurnIndex}` : ""}
        </span>
      </div>

      {series.length === 0 ? (
        <p className="trace-empty">No per-turn token or cost data recorded for this run.</p>
      ) : (
        <div className="trace-charts-grid">
          <div className="trace-chart-box">
            <div className="trace-chart-box__head">
              <span>Context Window Growth (tokens)</span>
              <span className="trace-chart-legend">
                <span><i className="trace-dot" data-series="cache" />Cache read</span>
                <span><i className="trace-dot" data-series="input" />Fresh input</span>
                <span><i className="trace-dot" data-series="output" />Output</span>
              </span>
            </div>
            <div className="trace-chart-canvas">
              <ResponsiveContainer width="100%" height={200}>
                <AreaChart
                  data={series}
                  syncId="trace-turns"
                  onClick={handleChartClick}
                  margin={{ top: 8, right: 12, left: 0, bottom: 0 }}
                >
                  <CartesianGrid strokeDasharray="3 3" stroke="var(--line)" />
                  <XAxis
                    dataKey="turn_index"
                    tickFormatter={(v) => `T${v}`}
                    stroke="var(--ink-3)"
                    fontSize={11}
                  />
                  <YAxis
                    tickFormatter={(v) => formatTokensCompact(Number(v))}
                    stroke="var(--ink-3)"
                    fontSize={11}
                    width={52}
                  />
                  <Tooltip
                    formatter={(val, name) => [formatTokensCompact(Number(val)), String(name)]}
                    labelFormatter={(label) => `Turn ${label}`}
                    contentStyle={{
                      background: "var(--surface-1)",
                      border: "1px solid var(--line)",
                      fontSize: "12px",
                    }}
                  />
                  <Area
                    type="monotone"
                    dataKey="cache_read"
                    name="Cache read"
                    stackId="ctx"
                    stroke="var(--state-ready)"
                    fill="var(--state-ready)"
                    fillOpacity={0.35}
                    isAnimationActive={false}
                  />
                  <Area
                    type="monotone"
                    dataKey="fresh_input"
                    name="Fresh input"
                    stackId="ctx"
                    stroke="var(--state-moving)"
                    fill="var(--state-moving)"
                    fillOpacity={0.55}
                    isAnimationActive={false}
                  />
                  <Area
                    type="monotone"
                    dataKey="output"
                    name="Output"
                    stackId="ctx"
                    stroke="var(--state-work)"
                    fill="var(--state-work)"
                    fillOpacity={0.65}
                    isAnimationActive={false}
                  />
                </AreaChart>
              </ResponsiveContainer>
            </div>
          </div>

          <div className="trace-chart-box">
            <div className="trace-chart-box__head">
              <span>
                Cumulative Est. Cost <span className="trace-est-tag">est.</span>
              </span>
              <span className="trace-mono trace-muted">
                Peak {formatEstUSD(series[series.length - 1]?.cumulative_cost_usd ?? 0)}
              </span>
            </div>
            <div className="trace-chart-canvas">
              <ResponsiveContainer width="100%" height={200}>
                <LineChart
                  data={series}
                  syncId="trace-turns"
                  onClick={handleChartClick}
                  margin={{ top: 8, right: 12, left: 0, bottom: 0 }}
                >
                  <CartesianGrid strokeDasharray="3 3" stroke="var(--line)" />
                  <XAxis
                    dataKey="turn_index"
                    tickFormatter={(v) => `T${v}`}
                    stroke="var(--ink-3)"
                    fontSize={11}
                  />
                  <YAxis
                    tickFormatter={(v) => formatEstUSD(Number(v))}
                    stroke="var(--ink-3)"
                    fontSize={11}
                    width={56}
                  />
                  <Tooltip
                    formatter={(val) => [`${formatEstUSD(Number(val))} est.`, "Cumulative"]}
                    labelFormatter={(label) => `Turn ${label}`}
                    contentStyle={{
                      background: "var(--surface-1)",
                      border: "1px solid var(--line)",
                      fontSize: "12px",
                    }}
                  />
                  <Line
                    type="monotone"
                    dataKey="cumulative_cost_usd"
                    name="Cumulative est. USD"
                    stroke="var(--state-cause)"
                    strokeWidth={2}
                    dot={{ r: 3 }}
                    activeDot={{ r: 5 }}
                    isAnimationActive={false}
                  />
                </LineChart>
              </ResponsiveContainer>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
