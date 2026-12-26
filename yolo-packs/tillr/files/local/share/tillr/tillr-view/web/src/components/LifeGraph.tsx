import type { ItemLife, LifeNode } from "../models/types";
import { EntityLink } from "./EntityLink";

function NodeCard({ node, life }: { node: LifeNode; life: ItemLife }) {
  const chain = node.chain >= 0 ? life.chains[node.chain] : null;
  const join = life.joins.find(j => j.id === node.id);
  const c = node.claim;
  return <article className="life-node" data-state={node.state} aria-label={`Life node ${node.id}`}>
    <h4>{node.id}</h4>
    <p>{node.kind}{node.seat ? ` · ${node.seat}` : ""}{node.write ? " · writes" : ""} · {node.fog ? "fog" : node.state}</p>
    {node.fog && node.rule ? <p>added by rule {node.rule}</p> : null}
    {chain ? <p>continues one session: {chain.join(" → ")}</p> : null}
    {join ? <p>joins {join.branches.length} parallel branches: {join.branches.join(", ")}</p> : null}
    {c ? <p>claimed by {c.by}{c.lane ? ` · lane ${c.lane}` : ""}{c.backend ? ` · ${c.backend}` : ""}{c.model ? ` · ${c.model}` : ""}{c.effort ? ` · ${c.effort}` : ""}</p> : null}
    {!node.fog ? <p>segments: {node.segments}</p> : null}
    {node.ending ? <p>ending: {node.ending.cause}{node.ending.evidence ? ` · ${node.ending.evidence}` : ""}{node.ending.next_actor ? ` · next: ${node.ending.next_actor}` : ""}</p> : null}
    {node.executions?.map(ex => <p key={ex.run_id}>run <EntityLink kind="run" id={ex.run_id} /> · <a href={ex.log?.transcript_url || `#/run/${encodeURIComponent(ex.run_id)}`}>transcript</a></p>)}
    {node.exceptions.length ? <details open><summary>{node.exceptions.length} exception{node.exceptions.length === 1 ? "" : "s"}</summary><ul>{node.exceptions.map((e, i) => <li key={i}>{e}</li>)}</ul></details> : null}
    {node.children_unknown ? <p>children: cannot be known</p> : null}
    {node.children?.map(child => <article key={child.id} className="life-child" aria-label={`Hoisted child ${child.id}`}><strong>{child.origin}</strong> · {child.id} · {child.kind} · {child.state}</article>)}
  </article>;
}

export function LifeGraph({ life }: { life?: ItemLife }) {
  if (!life) return null;
  const byId = new Map(life.nodes.map(n => [n.id, n]));
  const def = life.definition;
  return <section aria-label="Whole-life graph" className="life-graph">
    <h2>Graph · {life.nodes.length} node{life.nodes.length === 1 ? "" : "s"}{life.source === "single-node" ? " (ran as one node)" : ` · revision ${life.revision}`}</h2>
    <p>exceptions: {life.exception_count}</p>
    {life.layers.map((ids, layer) => ids.length ? <div key={layer} className="life-layer" aria-label={`Layer ${layer}`}>
      {ids.map(id => byId.get(id)).filter((n): n is LifeNode => !!n).map(node => <NodeCard key={node.id} node={node} life={life} />)}
    </div> : null)}
    {life.waits.map((w, i) => <p key={i} className="life-wait" role="status">waiting{w.after.length ? ` after ${w.after.join(", ")}` : ""}: {w.reason} · mover: {w.mover_item ? <EntityLink kind="item" id={w.mover_item} /> : w.mover}</p>)}
    {def.trunk && def.differs ? <section aria-label="Definition in force"><h3>Definition in force</h3>
      <p>branch{def.by ? ` (revised by ${def.by})` : ""}: {def.title}</p>
      <p>trunk: {def.trunk.title}</p>
      {def.body !== undefined || def.trunk.body !== undefined ? <><pre>{def.body ?? ""}</pre><pre>{def.trunk.body ?? ""}</pre></> : null}
    </section> : null}
    {life.revisions.length ? <details aria-label="Graph revisions"><summary>{life.revisions.length} graph revision{life.revisions.length === 1 ? "" : "s"}</summary>
      <ol>{life.revisions.map(r => <li key={r.revision}>revision {r.revision} · {r.nodes} nodes
        {r.added.length ? ` · added ${r.added.map(id => r.rules?.[id] ? `${id} (rule ${r.rules[id]})` : id).join(", ")}` : ""}
        {r.removed.length ? ` · removed ${r.removed.join(", ")}` : ""}</li>)}</ol></details> : null}
  </section>;
}
