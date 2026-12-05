import { useAuditsQuery } from "../models/queries";
import type { AuditLoopsData } from "../models/types";
import { RefusalState, refusalCode } from "./RefusalState";
import { EntityLink } from "./EntityLink";

function formatTimestamp(ms?: number | null): string {
  if (!ms) return "not recorded";
  return new Date(ms).toISOString();
}

export function AuditsPanel({ data }: { data: AuditLoopsData }) {
  const { counts, loop_summaries, cycles, briefs, cluster_trends } = data;
  return (
    <main className="entity-page">
      <h1>Audit Loops</h1>
      <p>
        Cycles: <strong>{counts.total_cycles}</strong> (open {counts.open_cycles}, unverified{" "}
        {counts.unverified_cycles}, closed {counts.closed_cycles}, escalated {counts.escalated_cycles}) ·
        Pending Brainstorm Briefs: <strong>{counts.open_briefs}</strong> / {counts.total_briefs}
      </p>

      <section aria-label="Loop health">
        <h2>Loop health</h2>
        {loop_summaries.length === 0 ? (
          <p>No composable audit loop cycles recorded yet.</p>
        ) : (
          <table>
            <thead>
              <tr>
                <th>Loop</th>
                <th>Total</th>
                <th>Open</th>
                <th>Closed</th>
                <th>Escalated</th>
                <th>Latest cycle</th>
                <th>Checkpoints (pass / fail)</th>
              </tr>
            </thead>
            <tbody>
              {loop_summaries.map((ls) => (
                <tr key={ls.loop_id}>
                  <td><code>{ls.loop_id}</code></td>
                  <td>{ls.total_cycles}</td>
                  <td>{ls.open_count}</td>
                  <td>{ls.closed_count}</td>
                  <td>{ls.escalated_count}</td>
                  <td><code>{ls.latest_cycle_id ?? "-"}</code> ({ls.latest_state ?? "-"})</td>
                  <td>{ls.latest_passed_count} / {ls.latest_failure_count}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      <section aria-label="Owner Brainstorm Briefs">
        <h2>Owner Brainstorm Briefs</h2>
        {briefs.length === 0 ? (
          <p>No Owner Brainstorm Briefs recorded.</p>
        ) : (
          <div>
            {briefs.map((brief) => (
              <article key={brief.brief_id}>
                <h3>
                  [{brief.status}] {brief.title}
                </h3>
                <p>
                  Brief <code>{brief.brief_id}</code> · Shape <code>{brief.failure_shape}</code> ·{" "}
                  {brief.incident_count} incidents · {Math.round(brief.spend_share * 100)}% spend
                  {brief.decision_item_id ? (
                    <>
                      {" "}· Decision item <EntityLink kind="item" id={brief.decision_item_id} />
                    </>
                  ) : null}
                </p>
                {brief.shared_shape ? <p>{brief.shared_shape}</p> : null}
                <ul>
                  {brief.options.map((opt) => (
                    <li key={`${brief.brief_id}-${opt.label}`}>
                      <strong>{opt.label}: {opt.title}</strong> — {opt.summary} (blast: {opt.blast_radius}, cost: {opt.cost}, reversibility: {opt.reversibility})
                    </li>
                  ))}
                </ul>
                {brief.recommendation ? <p><strong>Recommendation:</strong> {brief.recommendation}</p> : null}
                <p><strong>Decision question:</strong> {brief.decision_question}</p>
              </article>
            ))}
          </div>
        )}
      </section>

      <section aria-label="Recent audit cycles">
        <h2>Recent cycles</h2>
        {cycles.length === 0 ? (
          <p>No recent audit cycles.</p>
        ) : (
          <table>
            <thead>
              <tr>
                <th>Cycle</th>
                <th>Loop</th>
                <th>State</th>
                <th>Passed checkpoints</th>
                <th>Missing / failed checkpoints</th>
                <th>Started</th>
              </tr>
            </thead>
            <tbody>
              {cycles.map((cyc) => (
                <tr key={cyc.cycle_id}>
                  <td><code>{cyc.cycle_id}</code></td>
                  <td><code>{cyc.loop_id}</code></td>
                  <td>{cyc.state}</td>
                  <td>{cyc.passed_checkpoints.length > 0 ? cyc.passed_checkpoints.join(", ") : "-"}</td>
                  <td>
                    {cyc.failed_checkpoints.length > 0
                      ? cyc.failed_checkpoints.map((f) => `${f.id}: ${f.reason}`).join("; ")
                      : "none"}
                  </td>
                  <td>{formatTimestamp(cyc.started_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      {cluster_trends.length > 0 ? (
        <section aria-label="Cluster trends">
          <h2>Cluster trends</h2>
          <table>
            <thead>
              <tr>
                <th>Failure shape</th>
                <th>Open briefs</th>
                <th>Total briefs</th>
                <th>Latest incidents</th>
                <th>Latest spend share</th>
              </tr>
            </thead>
            <tbody>
              {cluster_trends.map((tr) => (
                <tr key={tr.failure_shape}>
                  <td><code>{tr.failure_shape}</code></td>
                  <td>{tr.open_briefs}</td>
                  <td>{tr.total_briefs}</td>
                  <td>{tr.latest_incidents}</td>
                  <td>{Math.round(tr.latest_spend_share * 100)}%</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      ) : null}
    </main>
  );
}

export function AuditsPage({ route, live, paused }: { route: string; live: boolean; paused: boolean }) {
  const params = new URLSearchParams(route.split("?")[1]);
  const filter = {
    loop: params.get("loop") ?? undefined,
    state: params.get("state") ?? undefined,
    brief_status: params.get("brief_status") ?? undefined,
  };
  const query = useAuditsQuery(filter, live, paused, true);
  if (query.error) {
    return (
      <main className="entity-page">
        <RefusalState code={refusalCode(query.error)} message={query.error.message} onRetry={() => void query.refetch()} />
      </main>
    );
  }
  if (!query.data) {
    return (
      <main className="entity-page">
        <h1>Audit Loops</h1>
        <p>Loading audit loops…</p>
      </main>
    );
  }
  return <AuditsPanel data={query.data.data} />;
}
