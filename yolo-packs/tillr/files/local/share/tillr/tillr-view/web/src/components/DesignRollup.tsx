// A partly built design on the queue: the segmented bar, the child tasks it expands to,
// and each waiting task's questions as links into Vantage
// (docs/design/tillr-per-step-question-holds.md Section 5.1). These views only read.

import { useState } from "react";
import { vantageLink } from "../models/document";
import type { DesignRollup as Rollup, QuestionRef } from "../models/types";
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
  </span>;
}

export function DesignRollupView({ rollup, baseUrl = "" }: { rollup: Rollup; baseUrl?: string }) {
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
    </li>)}</ul> : null}
  </div>;
}

/** The roll-up and question chips one waiting row carries, or nothing when it has neither. */
export function RowQuestions({ row, baseUrl }: { row: { item_id: string; rollup?: Rollup; question_refs?: QuestionRef[]; question_holds?: QuestionRef[] }; baseUrl?: string }) {
  const questions = row.question_refs ?? row.question_holds ?? [];
  if (row.rollup) return <DesignRollupView rollup={row.rollup} baseUrl={baseUrl} />;
  if (!questions.length) return null;
  return <div className="row-questions">{questions.map(question => <div key={question.ref}><QuestionChip question={question} baseUrl={baseUrl ?? ""} /></div>)}</div>;
}
