// Lane-shim refusals and post-denial bypasses of one run, read through tillr-trace. This
// belongs on Run Detail only: status and Home carry no refusal counter (OQ-LS4).

import type { ShimRecord } from "../models/types";

export interface ShimRefusalsPanelProps {
  refusals: ShimRecord[];
  bypasses: ShimRecord[];
}

export function ShimRefusalsPanel({ refusals, bypasses }: ShimRefusalsPanelProps) {
  if (refusals.length === 0 && bypasses.length === 0) return null;
  const rows = [...refusals, ...bypasses].sort((a, b) => a.ts - b.ts);
  return (
    <section aria-label="Shim refusals and bypasses">
      <h2>Shim refusals &amp; bypasses</h2>
      <p>
        {refusals.length} refusal{refusals.length === 1 ? "" : "s"} · {bypasses.length} bypass
        {bypasses.length === 1 ? "" : "es"}
      </p>
      <table>
        <thead>
          <tr><th>Kind</th><th>Tool</th><th>Rule</th><th>Reason</th><th>Command</th></tr>
        </thead>
        <tbody>
          {rows.map((r, i) => (
            <tr key={`${r.kind}-${r.ts}-${i}`}>
              <td>{r.kind === "shim.bypass" ? "bypass" : "refusal"}</td>
              <td>{r.tool}</td>
              <td>{r.rule}</td>
              <td>{r.reason ?? ""}</td>
              <td>{r.argv?.join(" ") ?? ""}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  );
}
