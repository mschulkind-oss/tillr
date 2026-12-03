// A partly built design on the queue: the segmented bar, the child tasks it expands to,
// each waiting task's questions as links into Vantage, and (under --write only) the
// Release, Release all and Hold controls that change a task's question waits
// (docs/reference/tillr-per-step-question-holds.md Section 4.1 and Section 3.1).

import { useState } from "react";
import { postQuestionWait } from "../models/api";
import { vantageLink } from "../models/document";
import type { BlockerEntry, DependencyNotice, DesignRollup as Rollup, QuestionRef, QuestionWaitBody, RollupTask } from "../models/types";
import { BlockerList, CycleDiagnostic, DependencyNoticesList, MissingTargetDiagnostic } from "./BlockerBadges";
import { EntityLink } from "./EntityLink";

/** The bar's words: `2 landed · 1 running · 2 waiting on you`. */
export function rollupText(r: Rollup): string {
  return `${r.landed} landed · ${r.draining} running · ${r.waiting} waiting on you`;
}

export function QuestionChip({ question, baseUrl }: { question: QuestionRef; baseUrl: string }) {
  const [doc, id = ""] = question.ref.split("#");
  const href = vantageLink(baseUrl, doc, id);
  const label = id || question.ref;
  const tip = [question.title, question.reason].filter(Boolean).join(" — ");
  return <span className="question-chip">
    {baseUrl.trim() === ""
      ? <span className="chip question__link question__link--inert" aria-disabled="true" data-href={href} title={`${href} — no Vantage base URL is configured`}>{label}</span>
      : <a className="chip question__link" href={href} data-href={href} target="_blank" rel="noreferrer" title={tip || `open ${label} in Vantage`}>{label}</a>}
    {question.title ? <> “{question.title}”</> : null}{question.reason ? <> — {question.reason}</> : null}
    <BlockerList blockers={question.blocked_on} baseUrl={baseUrl} />
    <CycleDiagnostic cyclePath={question.cycle_path} />
    <MissingTargetDiagnostic missingTarget={question.missing_target} />
  </span>;
}

/**
 * The override controls for one task. Like `tillr item wait-question --reason`, every
 * change needs a reason: the buttons stay disabled until one is typed, and it is sent.
 */
export function QuestionControls({ task, onChanged }: { task: RollupTask; onChanged?: () => void }) {
  const [ref, setRef] = useState("");
  const [reason, setReason] = useState("");
  const [error, setError] = useState<string | null>(null);
  const why = reason.trim();
  const send = async (body: QuestionWaitBody) => {
    setError(null);
    try { await postQuestionWait(task.item_id, body); setReason(""); onChanged?.(); } catch (failure) { setError((failure as Error).message); }
  };
  const questions = task.questions ?? [];
  return <span className="question-controls">
    <input aria-label={`Reason for changing ${task.item_id}'s question waits`} placeholder="reason (required)" value={reason} onChange={event => setReason(event.target.value)} />
    {questions.map(question => <button key={question.ref} type="button" disabled={!why} aria-label={`Release ${task.item_id} from ${question.ref}`} onClick={() => void send({ op: "drop", ref: question.ref, reason: why })}>Release {question.ref.split("#")[1] ?? question.ref}</button>)}
    {questions.length > 1 ? <button type="button" disabled={!why} aria-label={`Release ${task.item_id} from every question`} onClick={() => void send({ op: "none", reason: why })}>Release all</button> : null}
    <input aria-label={`Question to hold ${task.item_id} on`} placeholder="<doc>#<id>" value={ref} onChange={event => setRef(event.target.value)} />
    <button type="button" aria-label={`Hold ${task.item_id}`} disabled={!ref.trim() || !why} onClick={() => { void send({ op: "add", ref: ref.trim(), reason: why }); setRef(""); }}>Hold</button>
    {error ? <span role="alert"> {error}</span> : null}
  </span>;
}

export function DesignRollupView({ rollup, baseUrl = "", writesEnabled = false, onChanged }: { rollup: Rollup; baseUrl?: string; writesEnabled?: boolean; onChanged?: () => void }) {
  const [open, setOpen] = useState(false);
  const pct = (n: number) => (rollup.total ? (100 * n) / rollup.total : 0);
  const tasks = rollup.tasks.filter(task => task.state !== "landed" || open);
  return <div className="design-rollup" data-design={rollup.design}>
    <span className="design-rollup__bar" aria-hidden="true">
      <span className="design-rollup__landed" style={{ width: `${pct(rollup.landed)}%` }} />
      <span className="design-rollup__running" style={{ width: `${pct(rollup.draining)}%` }} />
      <span className="design-rollup__waiting" style={{ width: `${pct(rollup.waiting)}%` }} />
    </span>
    <span className="design-rollup__text" aria-label="Design progress">{rollupText(rollup)}</span>{" "}
    <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? "Hide tasks" : "Show tasks"}</button>
    {open ? <ul className="design-rollup__tasks">{tasks.map(task => <li key={task.item_id} data-task={task.item_id}>
      <EntityLink kind="item" id={task.item_id} /> · {task.state}
      {(task.questions ?? []).map(question => <div key={question.ref}><QuestionChip question={question} baseUrl={baseUrl} /></div>)}
      {writesEnabled && task.state !== "landed" ? <QuestionControls task={task} onChanged={onChanged} /> : null}
    </li>)}</ul> : null}
  </div>;
}

/** The roll-up, question chips, structured blockers, diagnostics, and advisory notices one waiting row carries. */
export function RowQuestions({ row, baseUrl = "", writesEnabled = false, onChanged }: {
  row: {
    item_id: string;
    rollup?: Rollup;
    question_refs?: QuestionRef[];
    question_holds?: QuestionRef[];
    blocked_on?: BlockerEntry[];
    cycle_path?: string[];
    missing_target?: string;
    dependency_notices?: DependencyNotice[];
  };
  baseUrl?: string;
  writesEnabled?: boolean;
  onChanged?: () => void;
}) {
  const questions = row.question_refs ?? row.question_holds ?? [];
  const hasBlockers = (row.blocked_on?.length ?? 0) > 0;
  const hasCycle = (row.cycle_path?.length ?? 0) > 0;
  const hasMissing = Boolean(row.missing_target);
  const hasNotices = (row.dependency_notices?.length ?? 0) > 0;
  if (!row.rollup && !questions.length && !hasBlockers && !hasCycle && !hasMissing && !hasNotices) {
    return null;
  }
  return <div className="row-questions">
    {row.rollup ? <DesignRollupView rollup={row.rollup} baseUrl={baseUrl} writesEnabled={writesEnabled} onChanged={onChanged} /> : null}
    {!row.rollup && questions.length > 0 ? <>
      {questions.map(question => <div key={question.ref}><QuestionChip question={question} baseUrl={baseUrl} /></div>)}
      {writesEnabled ? <QuestionControls task={{ item_id: row.item_id, state: "", questions }} onChanged={onChanged} /> : null}
    </> : null}
    {hasBlockers ? <div><BlockerList blockers={row.blocked_on} baseUrl={baseUrl} /></div> : null}
    <CycleDiagnostic cyclePath={row.cycle_path} />
    <MissingTargetDiagnostic missingTarget={row.missing_target} />
    <DependencyNoticesList notices={row.dependency_notices} />
  </div>;
}
