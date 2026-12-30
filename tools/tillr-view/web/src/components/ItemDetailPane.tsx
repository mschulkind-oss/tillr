// The selected item, in full: what it is, what holds it, the fence it may change, the
// criteria its verdict is judged against, its runs — and its design document as metadata
// and a link into Vantage, which renders the document. Every absence on this pane is
// named: an item with no fence, no run, no design document or no recorded blocker says
// which of those it is instead of rendering an empty box.

import { useState, type ReactNode } from "react";

import { BlockerList } from "./BlockerBadges";
import { CommentThreads } from "./Designers";
import { DocumentPane } from "./DocumentPane";
import { EpistemicBadge } from "./EpistemicBadge";
import { RefusalState, refusalCode } from "./RefusalState";
import type { RefusalSentence } from "./RefusalState";
import { StateGlyph } from "./StateGlyph";
import { relativeTime, stateLabel } from "../models/board";
import { vantageLink } from "../models/document";
import type { DocumentPaneProps } from "./DocumentPane";
import type { CitedDecision, CriterionView, ItemData, ItemDetailHookData, ItemProjection, LiveProofFlag, LiveRunView, OwedProof, Question, RunSummary } from "../models/types";

function CopyCommand({ command }: { command: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <span className="settled-conflict__cmd">
      <code>{command}</code>{" "}
      <button
        type="button"
        className="btn btn--quiet"
        onClick={() => {
          navigator.clipboard?.writeText(command);
          setCopied(true);
        }}
      >
        {copied ? "Copied" : "Copy"}
      </button>
    </span>
  );
}

export function SettledDecisionConflictCard({
  itemId,
  filedBy,
  requestWords,
  bodyRef,
  mover,
  citedDecisions,
  runId,
  evidence,
}: {
  itemId: string;
  filedBy?: string;
  requestWords?: string;
  bodyRef?: string;
  mover?: string;
  citedDecisions: CitedDecision[];
  runId?: string;
  evidence?: string;
}) {
  if (!citedDecisions.length) return null;
  const actor = mover === "operator" || mover === "owner" ? mover : "owner";
  const ids = citedDecisions.map((d) => d.id).join(", ");
  const closeCmd = `tillr item close --item ${itemId} --by ${actor} --reason "conflicts with ${ids}"`;
  const retryCmd = runId
    ? `tillr drain retry --item ${itemId} --run ${runId} --by ${actor} --why "deliver within ${ids}"`
    : `tillr drain retry --item ${itemId} --by ${actor} --why "deliver within ${ids}"`;

  return (
    <section className="section settled-conflict" aria-label="Settled-decision conflict">
      <div className="section__head">
        <h2 className="section__title">Settled-decision conflict</h2>
        <span className="section__note chip">waiting on {actor}</span>
      </div>
      <div className="settled-conflict__grid">
        <div className="settled-conflict__asked">
          <h3>
            What was asked{" "}
            <span className="chip">{filedBy || "unrecorded"}</span>
          </h3>
          {requestWords ? (
            <pre className="request-words">{requestWords}</pre>
          ) : (
            <p>{bodyRef ? <>Document: <code>{bodyRef}</code></> : "No request words recorded."}</p>
          )}
        </div>
        <div className="settled-conflict__broken">
          <h3>Settled decisions broken</h3>
          <ul>
            {citedDecisions.map((d) => {
              const [docPath, anchor] = d.source.split("#", 2);
              const isDoc = docPath.startsWith("docs/");
              return (
                <li key={d.id}>
                  <strong>{d.id}</strong>{" "}
                  <EpistemicBadge state="observed" />{" "}
                  <span className="chip">
                    {d.authority === "owner" ? "owner ruling" : "designer decision"}
                  </span>{" "}
                  {d.named_in_request ? <span className="chip">named in request</span> : null}
                  {isDoc ? (
                    <a href={`/doc/${encodeURIComponent(docPath)}${anchor ? `#${anchor}` : ""}`}>
                      <code>{d.source}</code>
                    </a>
                  ) : (
                    <code>{d.source}</code>
                  )}
                  <div>{d.summary}</div>
                </li>
              );
            })}
          </ul>
        </div>
      </div>
      {evidence ? (
        <div className="settled-conflict__evidence">
          <h3>Worker evidence{runId ? <> (<code>{runId}</code>)</> : null}</h3>
          <p>{evidence}</p>
        </div>
      ) : null}
      <div className="settled-conflict__actions">
        <h3>Exit commands</h3>
        <div><CopyCommand command={closeCmd} /></div>
        <div><CopyCommand command={retryCmd} /></div>
      </div>
    </section>
  );
}

export interface ItemHookDetailProps {
  data: ItemDetailHookData | undefined;
  error: Error | null;
  pending: boolean;
  onRetry: () => void;
}

export interface ItemDetailPaneProps {
  itemId: string | null;
  item: ItemData | undefined;
  itemError: Error | null;
  loading: boolean;
  onRetry: () => void;
  latestRun: RunSummary | null;
  /** When the store last touched the item, from the snapshot's row for it. */
  updatedAtMs: number | null;
  selectedRunId: string | null;
  onSelectRun: (runId: string) => void;
  doc: DocumentPaneProps;
  hookDetail?: ItemHookDetailProps;
  onBack?: () => void;
}

/** The item route's own refusals. A code that is not here falls through to the shared
 * component's `the face refused: <code>` branch, which is what makes an unrecognised code
 * a refusal rather than an empty pane. */
const ITEM_REFUSALS: Record<string, RefusalSentence> = {
  "item-not-found": {
    title: "The item is not in the store",
    body: "The store does not carry this item, which is a defect in the link rather than an item with nothing recorded.",
    tone: "notice--blocked",
    retry: true,
  },
};

const INTAKE_SOURCE_LABELS: Record<string, string> = {
  "sync-design": "Roadmap design sync",
  "sync-plan": "Companion-plan task sync",
  "sync-block": "Item-comment sync",
  idea: "Saved idea",
  comment: "Owner review comment",
  request: "Request",
  "doc-triage": "Document triage",
  split: "Split part",
  generated: "Loop repair",
  apply: "Structured record",
};

export function intakeSourceLabel(source?: string): string {
  if (!source) return "not recorded";
  return INTAKE_SOURCE_LABELS[source] ?? source;
}

function Facts({
  detail,
  latestRun,
  updatedAtMs,
}: {
  detail: ItemData["item"];
  latestRun: RunSummary | null;
  updatedAtMs: number | null;
}) {
  const fence = detail.allowed_paths;
  return (
    <>
      <dl className="detail__facts">
        <div className="fact">
          <dt className="fact__label">Fence</dt>
          <dd className="fact__value">
            {fence.length === 0
              ? "no path is allowed"
              : `${fence.length} allowed ${fence.length === 1 ? "path" : "paths"}`}
          </dd>
        </div>
        <div className="fact">
          <dt className="fact__label">Door</dt>
          <dd className="fact__value">
            {intakeSourceLabel(detail.intake_source)}
          </dd>
        </div>
        <div className="fact">
          <dt className="fact__label">Latest run</dt>
          <dd className="fact__value">
            {latestRun ? latestRun.run_id : "the store records no run"}
          </dd>
        </div>
        <div className="fact">
          <dt className="fact__label">Updated</dt>
          <dd className="fact__value">{relativeTime(updatedAtMs)}</dd>
        </div>
        <div className="fact">
          <dt className="fact__label">Raw state</dt>
          <dd className="fact__value">
            <code>{detail.projected_state.raw_state}</code>
          </dd>
        </div>
      </dl>
    </>
  );
}

/** WhyBlocked names what holds a blocked item. A blocked item with no blocker record is
 * itself a fact worth saying out loud, so it renders as a named absence, not as silence. */
function WhyBlocked({
  projection,
  blockedBy,
}: {
  projection: ItemProjection;
  blockedBy: string[];
}) {
  const waitingOn = projection.waiting_on ?? [];
  const why = projection.underlying ?? "";
  if (why === "" && blockedBy.length === 0 && waitingOn.length === 0) {
    return (
      <div className="blocked-reason">
        <strong>Blocked</strong>
        <p className="blocked-reason__why">
          the store records no reason it is blocked <EpistemicBadge state="absent" />
        </p>
      </div>
    );
  }
  return (
    <div className="blocked-reason">
      <strong>Blocked</strong>
      {why ? <p className="blocked-reason__why">{why}</p> : null}
      {waitingOn.length > 0 ? (
        <p className="blocked-reason__why">
          waiting on{" "}
          {waitingOn.map((w, idx) => {
            const itemTarget = w.startsWith("item:") ? w.slice("item:".length) : "";
            return (
              <span key={w}>
                {idx > 0 ? ", " : null}
                {itemTarget ? <a href={`/items/${encodeURIComponent(itemTarget)}`}>{itemTarget}</a> : w}
              </span>
            );
          })}
        </p>
      ) : null}
      {blockedBy.length > 0 ? (
        <ul className="chips" style={{ marginTop: "var(--s1)" }}>
          {blockedBy.map((id) => (
            <li key={id}>
              <span className="chip">{id}</span>
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
}

function Criterion({
  criterion,
  claimed,
  owed,
  latestLiveRun,
}: {
  criterion: CriterionView;
  claimed: boolean;
  owed?: OwedProof;
  latestLiveRun?: LiveRunView;
}) {
  const done = criterion.state === "done";
  const isLiveRun = criterion.claim_class === "live-run";
  const supersessions = criterion.supersessions ?? [];
  return (
    <li className={done ? "criterion criterion--done" : "criterion"}>
      <span className="criterion__mark" aria-hidden="true">
        {done ? "✓" : ""}
      </span>
      <div>
        <div>
          <span className="criterion__id">{criterion.criterion_id} —</span>{" "}
          {supersessions.length > 0 ? (
            <>
              <span className="chip">superseded ×{supersessions.length}</span>{" "}
            </>
          ) : null}
          {criterion.text}{" "}
          <span className="criterion__state">
            ({done ? "done" : criterion.state === "" ? "open" : criterion.state}){claimed ? " · ~claimed · derived (worker report, not a verdict)" : ""}
          </span>
          {isLiveRun ? (
            <span className="criterion__live">
              {" "}· live-run{criterion.live_check ? ` (${criterion.live_check})` : ""}
              {owed ? ` · owed on ${owed.landed_sha.slice(0, 7)} (${owed.live_state}, ${owed.mover})` : ""}
              {latestLiveRun ? ` · ${latestLiveRun.live_run_id} (${latestLiveRun.result})` : ""}
              {latestLiveRun?.log_path ? ` · log: ${latestLiveRun.log_path}` : ""}
            </span>
          ) : null}
        </div>
        {supersessions.length > 0 ? (
          <ul className="criterion__supersessions" aria-label={`Supersession history for ${criterion.criterion_id}`}>
            {supersessions.map((s) => (
              <li key={s.seq} className="criterion__supersession">
                <div>
                  <strong>#{s.seq}</strong> <em>replaced</em>{" "}
                  <span className="criterion__prior">{s.prior_text}</span>{" "}
                  <span>with</span>{" "}
                  <span className="criterion__replacement">{s.new_text}</span>
                </div>
                <div className="criterion__supersession-meta">
                  Reason: {s.reason} · by {s.by || "not recorded"} ·{" "}
                  <time dateTime={s.at}>{s.at}</time>
                </div>
              </li>
            ))}
          </ul>
        ) : null}
      </div>
    </li>
  );
}

function Section({
  title,
  note,
  children,
}: {
  title: string;
  note?: string;
  children: ReactNode;
}) {
  return (
    <section className="section">
      <div className="section__head">
        <h2 className="section__title">{title}</h2>
        {note ? <span className="section__note">{note}</span> : null}
      </div>
      {children}
    </section>
  );
}

function ItemQuestionsSection({ item, baseUrl }: { item: ItemData; baseUrl: string }) {
  if (!item.questions_state) return null;
  const source = item.questions_source || item.item.design_doc;
  if (item.questions_state === "questions-unknown") {
    return (
      <Section title="Open questions" note={source || undefined}>
        <p className="empty">
          <EpistemicBadge state="unreadable" /> question state unknown: the Vantage index was unavailable
        </p>
      </Section>
    );
  }
  if (item.questions_state === "design-doc-missing") {
    return (
      <Section title="Open questions" note={source || undefined}>
        <p className="empty">
          <EpistemicBadge state="absent" /> the design document is not there
        </p>
      </Section>
    );
  }
  const questions: Question[] = item.questions ?? [];
  const note = source ? `${questions.length} open · ${source}` : `${questions.length} open`;
  const configured = baseUrl.trim() !== "" && source !== "";
  return (
    <Section title="Open questions" note={note}>
      {questions.length === 0 ? (
        <p className="empty">no open questions</p>
      ) : (
        <ul className="question-list">
          {questions.map((question) => {
            const href = source ? vantageLink(baseUrl, source, question.question_id) : "";
            return (
              <li className="question" key={question.question_id}>
                {configured ? (
                  <a
                    className="question__link"
                    href={href}
                    data-href={href}
                    target="_blank"
                    rel="noreferrer"
                    title={`open ${question.question_id} in Vantage: ${href}`}
                  >
                    {question.question_id}
                  </a>
                ) : (
                  <span
                    className="question__link question__link--inert"
                    aria-disabled="true"
                    data-href={href || undefined}
                    title={
                      href
                        ? `${href} — no Vantage base URL is configured, so this link goes nowhere`
                        : undefined
                    }
                  >
                    {question.question_id}
                  </span>
                )}
                <span className="question__text">{question.text}</span>
                {question.preference ? (
                  <span className="question__tag" title="the design states a preference">
                    preference
                  </span>
                ) : null}
                {question.leaning ? (
                  <span className="question__leaning">leaning: {question.leaning}</span>
                ) : null}
                <BlockerList blockers={question.blocked_on} baseUrl={baseUrl} />
              </li>
            );
          })}
        </ul>
      )}
    </Section>
  );
}

function ItemHookDetailSection({
  hookDetail,
  bodyRef,
}: {
  hookDetail?: ItemHookDetailProps;
  bodyRef: string;
}) {
  if (!hookDetail) return null;
  if (hookDetail.error) {
    return (
      <Section title="Detail" note="fault">
        <div className="notice notice--blocked" role="alert">
          <strong>Detail hook failed</strong>
          <p>{hookDetail.error.message}</p>
          <button type="button" className="btn btn--quiet" onClick={hookDetail.onRetry}>
            Retry
          </button>
        </div>
      </Section>
    );
  }
  if (!hookDetail.data) return null;
  const { status, payload, detail } = hookDetail.data;
  if (status === "absent" || status === "none") return null;
  if (status === "fault") {
    return (
      <Section title="Detail" note="fault">
        <div className="notice notice--blocked" role="alert">
          <strong>Detail hook fault</strong>
          <p>{detail || "The detail hook reported a fault."}</p>
          <button type="button" className="btn btn--quiet" onClick={hookDetail.onRetry}>
            Retry
          </button>
        </div>
      </Section>
    );
  }
  const formatted = typeof payload === "string" ? payload : JSON.stringify(payload, null, 2);
  return (
    <Section title="Detail" note={bodyRef || undefined}>
      <pre className="detail__payload">{formatted}</pre>
    </Section>
  );
}

export function ItemDetailPane({
  itemId,
  item,
  itemError,
  loading,
  onRetry,
  latestRun,
  updatedAtMs,
  selectedRunId,
  onSelectRun,
  doc,
  hookDetail,
  onBack,
}: ItemDetailPaneProps) {
  if (itemId === null) {
    // With no selection, a read still in flight is a skeleton rather than a prompt: the
    // prompt says the board is ready for input, which is not true yet.
    return (
      <main className="pane pane--detail" aria-label="Item">
        {loading ? (
          <div className="skeleton" aria-label="reading the board">
            <span className="skeleton__line skeleton__line--title" />
            <span className="skeleton__line" style={{ width: "88%" }} />
            <span className="skeleton__line" style={{ width: "72%" }} />
            <span className="skeleton__line" style={{ width: "80%" }} />
          </div>
        ) : (
        <div className="takeaway">
          <div>
            <p className="takeaway__title">Nothing selected</p>
            Pick an item from the queue. <kbd>j</kbd> and <kbd>k</kbd> walk the queue,{" "}
            <kbd>/</kbd> filters it, and <kbd>Enter</kbd> opens the selected item&apos;s run in
            the inspector.
          </div>
        </div>
        )}
      </main>
    );
  }

  if (itemError) {
    return (
      <main className="pane pane--detail" aria-label="Item">
        <div className="pane__scroll pane__scroll--pad">
          <RefusalState
            code={refusalCode(itemError)}
            message={itemError.message}
            sentences={ITEM_REFUSALS}
            onRetry={onRetry}
          />
        </div>
      </main>
    );
  }

  if (!item) {
    return (
      <main className="pane pane--detail" aria-label="Item">
        <div className="pane__scroll pane__scroll--pad">
          <div className="skeleton" aria-label={loading ? "reading the item" : "no item"}>
            <span className="skeleton__line skeleton__line--title" />
            <span className="skeleton__line" style={{ width: "88%" }} />
            <span className="skeleton__line" style={{ width: "72%" }} />
          </div>
        </div>
      </main>
    );
  }

  const detail = item.item;
  const state = detail.projected_state.state;
  const open = item.criteria.filter((criterion) => criterion.state !== "done").length;
  const fence = detail.allowed_paths;

  return (
    <main className="pane pane--detail" aria-label="Item">
      <div className="pane__head">
        <h2 className="pane__title">Item</h2>
        <span className="pane__count">
          {onBack ? (
            <button type="button" className="btn btn--quiet" onClick={onBack}>
              ← Queue
            </button>
          ) : (
            <span>
              <kbd>j</kbd> <kbd>k</kbd> move
            </span>
          )}
        </span>
      </div>
      <div className="pane__scroll">
        <article className="detail">
          <header className="detail__head">
            <div className="detail__eyebrow">
              <span className="detail__id">{detail.item_id}</span>
              <span>·</span>
              <span>{detail.body_ref || "no body reference"}</span>
            </div>
            <h1 className="detail__title">{detail.title}</h1>
            <div className="detail__badges">
              <span className={`state-chip state-chip--${state}`}>
                <StateGlyph state={state} />
                {stateLabel(state)}
              </span>
              {latestRun ? (
                <button
                  type="button"
                  className="btn btn--quiet"
                  onClick={() => onSelectRun(latestRun.run_id)}
                  aria-pressed={latestRun.run_id === selectedRunId}
                >
                  run <code>{latestRun.run_id}</code> · {latestRun.state}
                  {latestRun.seat ? ` · seat ${latestRun.seat}` : ""} ·{" "}
                  {latestRun.usage_tokens ?? "unrecorded"} tokens
                </button>
              ) : (
                <span className="state-badge">no run</span>
              )}
              {item.linked_alerts && item.linked_alerts.length > 0 ? (
                <span className="detail__alert-badges" aria-label="Linked alert badges">
                  {item.linked_alerts.map((la) => (
                    <a
                      key={`${la.alert_id}:${la.relation}:${la.event_seq}`}
                      href={`/alert/${encodeURIComponent(la.alert_id)}`}
                      className={`state-badge state-badge--alert-${la.state}`}
                    >
                      alert {la.alert_id} · {la.rule_id} ({la.relation})
                    </a>
                  ))}
                </span>
              ) : null}
            </div>
          </header>

          <Facts detail={detail} latestRun={latestRun} updatedAtMs={updatedAtMs} />
          <p>Queue rank: {detail.place ?? "unranked"} · Age: {detail.age_seconds == null ? "unknown" : `${Math.floor(detail.age_seconds / 60)} min`} · Attempts shown: {item.attempts?.length ?? 0}</p>
          {item.mover ? <p>Next action: {item.mover}</p> : null}

          {state === "blocked" ? (
            <>
              <WhyBlocked projection={detail.projected_state} blockedBy={item.blocked_by} />
              {item.closed_blockers.length > 0 ? (
                <p role="alert" className="notice notice--blocked">
                  Blocked by closed item{item.closed_blockers.length === 1 ? "" : "s"} without landing: {item.closed_blockers.join(", ")}. Moved by owner/operator: remove the dependency or reopen the closed item{item.closed_blockers.length === 1 ? "" : "s"}.
                </p>
              ) : null}
            </>
          ) : null}

          <Section title="Fence" note={fence.length === 0 ? "no path is allowed" : undefined}>
            {fence.length === 0 ? (
              <p className="empty">
                the store records no allowed path for this item <EpistemicBadge state="absent" />
              </p>
            ) : (
              <ul className="chips">
                {fence.map((path) => (
                  <li key={path}>
                    <span className="chip">{path}</span>
                  </li>
                ))}
              </ul>
            )}
          </Section>

          <Section
            title="Criteria"
            note={`${open} open · ${item.criteria.length} total`}
          >
            {item.criteria.length === 0 ? (
              <p className="empty">
                the store carries no criterion for this item{" "}
                <EpistemicBadge state="absent" />
              </p>
            ) : (
              <ul className="render-list">
                {item.criteria.map((criterion) => {
                  const owed = item.owed_proofs?.find((o) => o.criterion_id === criterion.criterion_id);
                  const latestLiveRun = criterion.live_check
                    ? item.live_runs?.find((lr) => lr.check_id === criterion.live_check)
                    : item.live_runs?.[0];
                  return (
                    <Criterion
                      key={criterion.criterion_id}
                      criterion={criterion}
                      claimed={!!item.progress?.some((claim) => claim.criterion_id === criterion.criterion_id)}
                      owed={owed}
                      latestLiveRun={latestLiveRun}
                    />
                  );
                })}
              </ul>
            )}
            {item.live_proof_flags && item.live_proof_flags.length > 0 ? (
              <div className="live-proof-flags" aria-label="Upstream live proof flags">
                {item.live_proof_flags.map((flag: LiveProofFlag) => (
                  <p key={`${flag.blocker_id}:${flag.criterion_id}:${flag.status}`} className="live-proof-flags__item">
                    {flag.status === "failed"
                      ? `Upstream live failed: ${flag.blocker_id} (${flag.criterion_id}${flag.live_check ? ` · ${flag.live_check}` : ""}${flag.landed_sha ? ` @ ${flag.landed_sha.slice(0, 7)}` : ""})`
                      : `Upstream live proof owed: ${flag.blocker_id} (${flag.criterion_id}${flag.live_check ? ` · ${flag.live_check}` : ""}${flag.landed_sha ? ` @ ${flag.landed_sha.slice(0, 7)}` : ""})`}
                  </p>
                ))}
              </div>
            ) : null}
          </Section>

          <Section title="Verdicts">
            {item.verdicts.length === 0 ? (
              <p className="empty">the store records no verdict for this item</p>
            ) : (
              <div style={{ overflowX: "auto" }}>
                <table aria-label="Verdicts" className="verdicts__table">
                  <thead>
                    <tr>{["Criterion", "Verdict", "Actor", "Actor kind", "Claim class", "Time"].map(label => (
                      <th scope="col" key={label}>{label}</th>
                    ))}</tr>
                  </thead>
                  <tbody>
                    {item.verdicts.map((verdict, index) => (
                      <tr key={index}>
                        <td>{verdict.criterion_id}</td>
                        <td>{verdict.verdict}</td>
                        <td>{verdict.actor.trim() || "not recorded"}</td>
                        <td>{verdict.actor_kind}</td>
                        <td>{verdict.claim_class}</td>
                        <td><time dateTime={verdict.recorded_at}>{verdict.recorded_at}</time></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </Section>

          {(item.early_landings?.length || item.early_cut_repairs?.length || item.final_landing) ? (
            <Section title="Landings" note="early landings first, then the final landing">
              {item.early_cut_repairs?.map((repair) => (
                <p key={repair.seq} role="status" className="notice">
                  Early-cut repair waiting on a running writer: {repair.kind}
                  {repair.detail ? ` — ${repair.detail}` : ""}
                  {repair.conflict_paths?.length ? ` (conflicts: ${repair.conflict_paths.join(", ")})` : ""}
                  {repair.pulled_paths?.length ? ` (pulled: ${repair.pulled_paths.join(", ")})` : ""}
                </p>
              ))}
              <ul className="timeline-list" aria-label="Early landings">
                {item.early_landings?.map((early) => (
                  <li key={early.landing_id}>
                    <strong>early landing {early.landing_id}</strong> · {early.result}
                    {early.reason ? ` · ${early.reason}` : ""}
                    {early.trunk_after ? <> · trunk_after <code>{early.trunk_after.slice(0, 12)}</code></> : null}
                    {early.cut_paths_state === "observed" ? (
                      <ul className="chips" aria-label={`Cut paths of ${early.landing_id}`}>
                        {early.cut_paths.map((path) => <li key={path} className="chip">{path}</li>)}
                      </ul>
                    ) : (
                      <> · cut paths <EpistemicBadge state="absent" /></>
                    )}
                  </li>
                ))}
                {item.final_landing ? (
                  <li key={`final-${item.final_landing.landing_id}`}>
                    <strong>final landing</strong> · {item.final_landing.result}
                    {item.final_landing.trunk_after ? <> · trunk_after <code>{item.final_landing.trunk_after.slice(0, 12)}</code></> : null}
                  </li>
                ) : item.attempts.flatMap((attempt) => attempt.landings ?? []).slice(-1).map((final) => (
                  <li key={`final-${final.attempt_id}`}>
                    <strong>final landing</strong> · {final.result}
                    {final.trunk_after ? <> · trunk_after <code>{final.trunk_after.slice(0, 12)}</code></> : null}
                  </li>
                ))}
              </ul>
            </Section>
          ) : null}

          {item.cited_decisions?.length ? (
            <SettledDecisionConflictCard
              itemId={detail.item_id}
              filedBy={item.filed_by}
              requestWords={item.request_words}
              bodyRef={detail.body_ref}
              mover={item.mover}
              citedDecisions={item.cited_decisions}
              runId={item.conflict_run_id}
              evidence={item.conflict_evidence}
            />
          ) : null}

          <Section title="Runs">
            {latestRun ? (
              <ul className="timeline-list">
                <li>
                  <button
                    type="button"
                    className="btn btn--quiet"
                    onClick={() => onSelectRun(latestRun.run_id)}
                  >
                    <code>{latestRun.run_id}</code>
                  </button>
                  <span className="pane__count">
                    {latestRun.state} · lane {latestRun.lane_id || "unrecorded"}
                    {latestRun.seat ? ` · seat ${latestRun.seat}` : ""} ·{" "}
                    {relativeTime(latestRun.started_at_ms)}
                  </span>
                </li>
              </ul>
            ) : (
              <p className="empty">
                the store records no run for this item — a run appears when a lane picks it up
              </p>
            )}
            {item.decisions.length > 0 ? (
              <ul className="timeline-list">
                {item.decisions.slice(-6).map((decision) => (
                  <li key={decision.decision_id}>
                    <EpistemicBadge state="observed" />
                    <span>
                      {decision.action} — {decision.reason || "no reason recorded"}
                    </span>
                    <span className="pane__count">{relativeTime(decision.dispatched_at_ms)}</span>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="empty">
                no tick decision is recorded for this item{" "}
                <EpistemicBadge state="absent" />
              </p>
            )}
          </Section>

          <Section title="Workflow">
            {detail.selected_workflow ? (
              <><code>{detail.selected_workflow}</code><p>Source: {detail.workflow_source || "not recorded"}</p></>
            ) : <p className="empty">Workflow selection not recorded</p>}
          </Section>
          {item.request_words ? (
            <section className="section" aria-label="Saved request words">
              <div className="section__head">
                <h2 className="section__title">Saved request words</h2>
                {item.filed_by ? <span className="section__note chip">filed by {item.filed_by}</span> : null}
                {item.filing_read ? (
                  <span className="section__note chip">
                    {item.filing_read.clean ? "filing read: clean" : `filing read: flagged (${item.filing_read.call_id})`}
                  </span>
                ) : item.runs?.some((r) => r.state === "running" && r.node === "filing-read") || item.decisions?.[0]?.reason === "filing-read" ? (
                  <span className="section__note chip">being read</span>
                ) : null}
              </div>
              <pre className="request-words">{item.request_words}</pre>
            </section>
          ) : null}
          {item.amendments?.length || item.rewrite_calls?.some((c) => c.status === "no-change") ? (
            <section className="section" aria-label="Amendments">
              <div className="section__head">
                <h2 className="section__title">Amendments</h2>
              </div>
              {item.amendments?.map((am) => (
                <article key={am.amendment_id} className="amendment-entry">
                  <div className="amendment-entry__meta">
                    <strong>{am.amendment_id}</strong> (seq {am.seq}) ·{" "}
                    <span>{am.created_at}</span> ·{" "}
                    <span>design run {am.design_run_id}</span>
                    {am.callers?.length ? <> · <span>called by {am.callers.join(", ")}</span></> : null}
                  </div>
                  {am.statement.reasons?.length ? (
                    <ul>
                      {am.statement.reasons.map((r, idx) => (
                        <li key={idx}><strong>{r.flaw}</strong>: {r.evidence}</li>
                      ))}
                    </ul>
                  ) : null}
                  {am.statement.readings?.length ? (
                    <ul>
                      {am.statement.readings.map((rd, idx) => (
                        <li key={idx}>
                          <code>{rd.quote}</code> → {rd.reading}
                          {rd.share_seat ? <> (share: {rd.share_seat})</> : null}
                        </li>
                      ))}
                    </ul>
                  ) : null}
                  {am.statement.scope?.length ? (
                    <ul>
                      {am.statement.scope.map((s, idx) => (
                        <li key={idx}>Scope: {s}</li>
                      ))}
                    </ul>
                  ) : null}
                  {am.replaced_criteria?.length ? (
                    <ul>
                      {am.replaced_criteria.map((rc) => (
                        <li key={rc.criterion_id}>
                          {rc.action === "move" ? (
                            <>
                              <strong>{rc.criterion_id}</strong> <em>*moved*</em> → <code>{rc.followup_id}</code> — {rc.old_text} · Reason: {rc.reason}
                            </>
                          ) : (
                            <>
                              <strong>{rc.criterion_id}</strong> <em>*replaced*</em> — Old: <span>{rc.old_text}</span> · New: <span>{rc.new_text}</span> · Reason: {rc.reason}
                            </>
                          )}
                        </li>
                      ))}
                    </ul>
                  ) : null}
                </article>
              ))}
              {item.rewrite_calls?.filter((c) => c.status === "no-change").map((nc) => (
                <article key={nc.call_id} className="amendment-no-change">
                  <strong>no change</strong> ({nc.call_id}, called by {nc.caller} for {nc.flaws.join(", ")})
                  {nc.design_run_id ? <> · design run {nc.design_run_id}</> : null}
                  {nc.answered_at ? <> · {nc.answered_at}</> : null}
                  {nc.no_change_reason ? <>: {nc.no_change_reason}</> : null}
                </article>
              ))}
            </section>
          ) : null}
          {item.edit_history?.length ? (
            <section className="section" aria-label="Edit history">
              <div className="section__head">
                <h2 className="section__title">Edit history</h2>
                {typeof item.edit_revision === "number" && item.edit_revision > 0 ? (
                  <span className="section__note chip">revision {item.edit_revision}</span>
                ) : null}
              </div>
              {item.edit_history.map((eh) => {
                const changedFields: Array<{ label: string; before: string; after: string }> = [];
                if ((eh.before.request_words ?? "") !== (eh.after.request_words ?? "")) {
                  changedFields.push({
                    label: "Request words",
                    before: eh.before.request_words ?? "",
                    after: eh.after.request_words ?? "",
                  });
                }
                if (eh.before.title !== eh.after.title) {
                  changedFields.push({ label: "Title", before: eh.before.title, after: eh.after.title });
                }
                if ((eh.before.task ?? "") !== (eh.after.task ?? "")) {
                  changedFields.push({ label: "Task", before: eh.before.task ?? "", after: eh.after.task ?? "" });
                }
                if ((eh.before.seat ?? "") !== (eh.after.seat ?? "")) {
                  changedFields.push({ label: "Seat", before: eh.before.seat ?? "", after: eh.after.seat ?? "" });
                }
                if ((eh.before.workflow ?? "") !== (eh.after.workflow ?? "")) {
                  changedFields.push({ label: "Workflow", before: eh.before.workflow ?? "", after: eh.after.workflow ?? "" });
                }
                if (eh.before.express !== eh.after.express) {
                  changedFields.push({
                    label: "Express",
                    before: eh.before.express ? "true" : "false",
                    after: eh.after.express ? "true" : "false",
                  });
                }
                const beforePaths = (eh.before.allowed_paths ?? []).join(", ");
                const afterPaths = (eh.after.allowed_paths ?? []).join(", ");
                if (beforePaths !== afterPaths) {
                  changedFields.push({
                    label: "Allowed paths",
                    before: beforePaths || "(none)",
                    after: afterPaths || "(none)",
                  });
                }
                const beforeCriteria = (eh.before.criteria ?? []).map((c) => `${c.criterion_id}: ${c.text}`).join("; ");
                const afterCriteria = (eh.after.criteria ?? []).map((c) => `${c.criterion_id}: ${c.text}`).join("; ");
                if (beforeCriteria !== afterCriteria) {
                  changedFields.push({
                    label: "Criteria",
                    before: beforeCriteria || "(none)",
                    after: afterCriteria || "(none)",
                  });
                }
                return (
                  <article key={eh.edit_id} className="edit-history-entry">
                    <div className="edit-history-entry__meta">
                      <strong>revision {eh.revision}</strong> ·{" "}
                      <span>{eh.edited_at}</span> ·{" "}
                      <span>edited by {eh.edited_by}</span>
                      {eh.wording_changed ? <> · <span className="chip">wording/criteria changed</span></> : null}
                      {eh.reason ? <> · <span>Reason: {eh.reason}</span></> : null}
                    </div>
                    {changedFields.length > 0 ? (
                      <ul>
                        {changedFields.map((cf) => (
                          <li key={cf.label}>
                            <strong>{cf.label}</strong> — Prior: <span>{cf.before || "(empty)"}</span> · Updated: <span>{cf.after || "(empty)"}</span>
                          </li>
                        ))}
                      </ul>
                    ) : (
                      <p className="empty">No field differences recorded</p>
                    )}
                  </article>
                );
              })}
            </section>
          ) : null}
          {item.left_undone?.length ? (
            <section className="section" aria-label="Left-undone lists">
              <div className="section__head">
                <h2 className="section__title">Left-undone lists</h2>
              </div>
              <ul>
                {item.left_undone.map((lu) => (
                  <li key={lu.entry_id} className="left-undone-entry">
                    <strong>{lu.entry_id}</strong> ({lu.status}) · run {lu.run_id} ·{" "}
                    {lu.criterion_id ? <strong>{lu.criterion_id}</strong> : null}
                    {lu.quote ? <code>{lu.quote}</code> : null} ·{" "}
                    <span>{lu.reason}</span>: {lu.evidence}
                    {lu.design_run_id || lu.answer_note || lu.amendment_id ? (
                      <div>
                        Answer{lu.design_run_id ? <> (design run {lu.design_run_id})</> : null}
                        {lu.amendment_id ? <> · {lu.amendment_id}</> : null}
                        {lu.answer_note ? <>: {lu.answer_note}</> : null}
                      </div>
                    ) : null}
                  </li>
                ))}
              </ul>
            </section>
          ) : null}
          {item.deferral_summary ? (
            <section className="section" aria-label="Deferred cases">
              <div className="section__head">
                <h2 className="section__title">Deferred cases</h2>
                {item.deferral_summary.summary ? (
                  <span className="section__note chip">{item.deferral_summary.summary}</span>
                ) : null}
              </div>
              {item.deferral_summary.needs_owner ? (
                <p className="blocked-reason">
                  <strong>Needs owner</strong>: one or more deferred follow-ups were closed without an owner release.
                </p>
              ) : null}
              <ul>
                {item.deferral_summary.cases.map((dc) => (
                  <li key={dc.label}>
                    <strong>{dc.label}</strong> ({dc.followup_id}, {dc.state || "unknown"})
                    {dc.is_remaining ? " [remaining]" : ""}: {dc.case_text}
                    {dc.needs_owner ? <> · <strong>needs owner (closed without owner release)</strong></> : null}
                    {dc.released ? <> · released by owner: {dc.owner_words}</> : null}
                  </li>
                ))}
              </ul>
            </section>
          ) : null}
          {item.deferred_from ? (
            <section className="section" aria-label="Deferred from">
              <div className="section__head">
                <h2 className="section__title">Deferred from</h2>
                <span className="section__note chip">{item.deferred_from.origin_item_id}</span>
              </div>
              <p>
                Origin request: <strong>{item.deferred_from.origin_item_id}</strong>
                {item.deferred_from.origin_title ? <> ({item.deferred_from.origin_title})</> : null}
                {" · "}case <code>{item.deferred_from.label}</code>: {item.deferred_from.case_text}
              </p>
              {item.deferred_from.needs_owner ? (
                <p className="blocked-reason">
                  <strong>Needs owner</strong>: closed without an owner release (<code>tillr item release-deferred {detail.item_id} --owner-words ...</code>).
                </p>
              ) : null}
              {item.deferred_from.released ? (
                <p>Released by owner: {item.deferred_from.owner_words}</p>
              ) : null}
              {item.amendment_gaps?.length ? (
                <ul>
                  {item.amendment_gaps.map((g) => (
                    <li key={g.gap_id}>
                      Gap from {g.item_id} ({g.followup_label}): {g.case} ({g.evidence.join(", ")})
                    </li>
                  ))}
                </ul>
              ) : null}
            </section>
          ) : null}
          {item.followups?.length ? (
            <section className="section" aria-label="Outside-work follow-ups">
              <div className="section__head">
                <h2 className="section__title">Outside-work follow-ups</h2>
                <span className="section__note chip">{item.followups.length}</span>
              </div>
              <ul>
                {item.followups.map((f) => (
                  <li key={f.followup_link_id}>
                    <code>{f.followup_link_id}</code> · <strong>{f.mode}</strong> · {f.disposition}
                    {f.target_item_id ? (
                      <>
                        {" → "}
                        <a href={`/items/${encodeURIComponent(f.target_item_id)}`}>{f.target_item_id}</a>
                      </>
                    ) : null}
                    {f.limit_scope ? <> ({f.limit_scope})</> : null}
                    {f.title ? <> — {f.title}</> : null}
                    {f.block_reason ? <> · reason: {f.block_reason}</> : null}
                    {f.saved_ref ? <> · snapshot: <code>{f.saved_ref}</code></> : null}
                  </li>
                ))}
              </ul>
            </section>
          ) : null}
          {item.followup_origins?.length ? (
            <section className="section" aria-label="Outside-work origins">
              <div className="section__head">
                <h2 className="section__title">Outside-work origins</h2>
                <span className="section__note chip">{item.followup_origins.length}</span>
              </div>
              <ul>
                {item.followup_origins.map((o) => (
                  <li key={o.followup_link_id}>
                    from <a href={`/items/${encodeURIComponent(o.source_item_id)}`}>{o.source_item_id}</a>{" "}
                    (<code>{o.source_run_id}</code>) · <strong>{o.mode}</strong> · {o.disposition}
                    {o.block_reason ? <> · reason: {o.block_reason}</> : null}
                    {o.saved_ref ? <> · snapshot: <code>{o.saved_ref}</code></> : null}
                  </li>
                ))}
              </ul>
            </section>
          ) : null}
          {item?.comments && <CommentThreads data={item.comments} />}
          <ItemHookDetailSection hookDetail={hookDetail} bodyRef={detail.body_ref} />
          <ItemQuestionsSection item={item} baseUrl={doc.baseUrl} />
          <Section title="Design document" note={detail.design_doc || "none named"}>
            <DocumentPane {...doc} />
          </Section>
        </article>
      </div>
    </main>
  );
}
