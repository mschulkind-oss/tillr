import type { EndedWork, SavedWork } from "../models/types";

/** Saved edits are recovery evidence, never a candidate to gate or land. */
export function PreservedWork({ records }: { records: SavedWork[] }) {
  if (!records.length) return null;
  return <section aria-label="Earlier uncommitted work"><h2>Earlier uncommitted work</h2>
    {records.map(record => <p key={record.ref}>{record.pruned ? "Earlier work was saved at " : "Earlier work exists at "}<code>{record.ref}</code>: {record.summary}. Stopped: {record.reason}.
      {record.index_ref ? <> Different staged contents: <code>{record.index_ref}</code>.</> : null}
      {record.pruned ? " The ref was removed after the item became terminal; this is its historical record." : " Inspect this ref before starting over. It is recovery evidence, not a candidate to gate or land."}
    </p>)}
  </section>;
}

/** Ended-item saves are work found in the lane of an item that had already ended. */
export function EndedWorkSaves({ records }: { records: EndedWork[] }) {
  if (!records.length) return null;
  return <section aria-label="Ended-item saves"><h2>Ended-item saves</h2>
    {records.map(record => <p key={record.ref}>Run {record.run_id} saved work at <code>{record.ref}</code> while item {record.item_id} was {record.item_state}: {record.files} {record.files === 1 ? "file" : "files"}, {record.bytes} bytes ({record.summary}). Stopped: {record.reason}.
      {record.index_ref ? <> Different staged contents: <code>{record.index_ref}</code>.</> : null} Disposition: {record.disposition}{record.hold_ref ? <> (held at <code>{record.hold_ref}</code>)</> : null}{record.target_item ? <> (moved to item {record.target_item})</> : null}. Inspect: <code>{record.inspect}</code>. It is recovery evidence, not a candidate to gate or land.
    </p>)}
  </section>;
}
