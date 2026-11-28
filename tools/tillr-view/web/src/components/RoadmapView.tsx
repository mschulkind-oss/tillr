// The roadmap's live build state: each entry of the mirrored roadmap in order, with its
// roll-up and the questions each waiting task holds on (design Section 5.3).

import type { RoadmapData } from "../models/types";
import { QuestionChip } from "./DesignRollup";
import { EntityLink } from "./EntityLink";
import { RefusalState, refusalCode } from "./RefusalState";

export function RoadmapView({ data, error, pending, baseUrl = "", onRetry }: { data?: RoadmapData; error?: Error | null; pending?: boolean; baseUrl?: string; onRetry?: () => void }) {
  if (error) return <main className="home"><h1>Roadmap</h1><RefusalState code={refusalCode(error)} message={error.message} onRetry={onRetry ?? (() => {})} /></main>;
  if (pending || !data) return <main className="home"><h1>Roadmap</h1><p role="status">Reading the roadmap…</p></main>;
  return <main className="home roadmap">
    <h1>Roadmap</h1>
    {data.entries.length === 0 ? <p>The roadmap links no designs.</p> : <ol className="roadmap__entries">{data.entries.map(entry => <li key={entry.design} value={entry.position} data-design={entry.design}>
      <code>{entry.design}</code> <span className="roadmap__status">[{entry.status}{entry.summary ? `: ${entry.summary}` : ""}]</span>
      {(entry.waiting ?? []).length ? <ul>{entry.waiting!.map(task => <li key={task.item_id}><EntityLink kind="item" id={task.item_id} /> waits on {(task.questions ?? []).map(question => <QuestionChip key={question.ref} question={question} baseUrl={baseUrl} />)}</li>)}</ul> : null}
    </li>)}</ol>}
  </main>;
}
