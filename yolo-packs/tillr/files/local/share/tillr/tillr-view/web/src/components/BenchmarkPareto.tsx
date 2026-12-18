// The quality-versus-latency-or-tokens scatter. Quality is the pass rate; the frontier is
// the set of candidates no other candidate beats on both axes. There is no dollar axis.

import { CartesianGrid, ResponsiveContainer, Scatter, ScatterChart, Tooltip, XAxis, YAxis } from "recharts";
import { paretoFrontier, paretoPoints, type BenchLeaderRow, type ParetoX } from "../models/benchmarks";

export function BenchmarkPareto({ rows, x }: { rows: BenchLeaderRow[]; x: ParetoX }) {
  const { points, unplotted } = paretoPoints(rows, x);
  const frontier = paretoFrontier(points);
  const frontierPoints = points.filter(p => frontier.has(p.index));
  const other = points.filter(p => !frontier.has(p.index));
  const xLabel = x === "median_wall_ms" ? "median latency (ms)" : "total tokens";
  return (
    <div className="bench-pareto">
      <div className="bench-pareto__chart" role="img" aria-label={`Pass rate against ${xLabel}, Pareto frontier marked`}>
        <ResponsiveContainer width="100%" height={260}>
          <ScatterChart margin={{ top: 8, right: 16, bottom: 24, left: 8 }}>
            <CartesianGrid strokeDasharray="3 3" />
            <XAxis type="number" dataKey="x" name={xLabel} label={{ value: xLabel, position: "insideBottom", offset: -12 }} />
            <YAxis type="number" dataKey="y" name="pass rate" domain={[0, 1]} label={{ value: "pass rate", angle: -90, position: "insideLeft" }} />
            <Tooltip cursor={{ strokeDasharray: "3 3" }} />
            <Scatter name="Pareto frontier" data={frontierPoints} fill="var(--bench-frontier, #1b7f3b)" shape="star" />
            <Scatter name="Dominated" data={other} fill="var(--bench-dominated, #8a8f98)" />
          </ScatterChart>
        </ResponsiveContainer>
      </div>
      <ul className="bench-pareto__legend" aria-label="Pareto legend">
        <li data-frontier="true">Frontier (★): {frontierPoints.map(p => p.label).join(", ") || "none"}</li>
        <li>Dominated: {other.map(p => p.label).join(", ") || "none"}</li>
        {unplotted.length ? <li data-unrecorded="true">Not plotted, unrecorded: {unplotted.join(", ")}</li> : null}
      </ul>
    </div>
  );
}
