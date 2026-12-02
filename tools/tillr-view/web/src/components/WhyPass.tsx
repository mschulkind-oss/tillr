import { QuestionChip } from "./DesignRollup";
import { EntityLink } from "./EntityLink";
import type { NoOrderedWorkStatus, WaitingRow, WhySource } from "../models/types";

/** Says which pass the waiting rows were read from and how old it is, or that no recorded
 * pass could answer and the planner ran (and why). */
export function WhySourceLine({ source }: { source?: WhySource }) {
  if (!source) return null;
  return <p aria-label="Waiting source" className="why-source">{source.kind === "pass"
    ? `The loop's last recorded decisions: as of pass ${source.pass_id}, ${source.age_s} s ago.`
    : `Planned on request, not read from a recorded pass: ${source.fallback ?? "no recorded pass"}.`}</p>;
}

/** Design documents with no item: a short list of their own, never mixed into the rows. */
export function DesignsWaiting({ designs }: { designs?: WaitingRow[] }) {
  if (!designs?.length) return null;
  return <section aria-label="Designs waiting" data-testid="designs-waiting">
    <h2>Designs waiting for an item · {designs.length}</h2>
    <ul>{designs.map(row => <li key={row.document}><EntityLink kind="doc" id={row.document ?? ""} /> · {row.why}</li>)}</ul>
  </section>;
}

/** OQ-OD2 Option A idle empty-queue banner: reports that no ordered work remains and
 * surfaces links to the open questions / owner holds blocking the next roadmap items. */
export function NoOrderedWorkBanner({ status, baseUrl = "" }: { status?: NoOrderedWorkStatus; baseUrl?: string }) {
  if (!status?.idle) return null;
  const blockers = status.blockers ?? [];
  const links = status.open_question_links ?? [];
  return <section aria-label="No ordered work" className="no-ordered-work" data-testid="no-ordered-work" role="status">
    <h3>{status.summary}</h3>
    {blockers.length > 0 ? <ul>{blockers.map((blocker, index) => <li key={`${blocker.item_id}-${blocker.kind}-${blocker.ref ?? index}`}>
      {blocker.kind === "open-question" && blocker.ref
        ? <><QuestionChip question={{ ref: blocker.ref, title: blocker.title, reason: blocker.reason }} baseUrl={baseUrl} />{blocker.item_id ? <> · <EntityLink kind="item" id={blocker.item_id} /></> : null}</>
        : <><EntityLink kind="item" id={blocker.item_id} /> — {blocker.mover || blocker.reason || "waiting on owner"}</>}
    </li>)}</ul> : links.length > 0 ? <ul>{links.map(ref => <li key={ref}><QuestionChip question={{ ref }} baseUrl={baseUrl} /></li>)}</ul> : null}
  </section>;
}
