import type { QueueOwedProofSummary, SnapshotData } from "../models/types";

export interface OwedProofBandProps {
  snapshot: SnapshotData | undefined;
  onSelectItem?: (itemId: string) => void;
}

function checkBadge(entry: QueueOwedProofSummary): string {
  const crit = entry.criterion_ids.length > 0 ? entry.criterion_ids.join(", ") : (entry.criterion_id ?? "");
  const check = entry.live_check
    ? entry.environment
      ? `${entry.live_check} @ ${entry.environment}`
      : entry.live_check
    : "manual";
  return crit ? `${crit} · ${check}` : check;
}

export function OwedProofBand({ snapshot, onSelectItem }: OwedProofBandProps) {
  const owed = snapshot?.owed_proofs ?? [];
  if (owed.length === 0) return null;

  return (
    <section className="owed-proof-band" aria-label="Owed live proofs">
      <div className="owed-proof-band__head">
        <span className="owed-proof-band__heading">Owed live proof · {owed.length}</span>
      </div>
      <ul className="owed-proof-band__list">
        {owed.map((entry) => {
          const shortSha = entry.landed_sha.slice(0, 7);
          const deps = entry.dependent_count;
          return (
            <li className="owed-proof-band__item" key={entry.item_id} data-live-state={entry.live_state}>
              <button
                type="button"
                className="owed-proof-band__row"
                title={`${entry.item_id} (${shortSha}) — ${entry.mover}`}
                onClick={() => onSelectItem?.(entry.item_id)}
              >
                <span className="owed-proof-band__title">{entry.title}</span>
                <span className="owed-proof-band__meta">
                  {shortSha ? <span className="owed-proof-band__sha">{shortSha}</span> : null}
                  <span className="owed-proof-band__check">{checkBadge(entry)}</span>
                  <span className="owed-proof-band__state">{entry.live_state}</span>
                  <span className="owed-proof-band__mover">{entry.mover}</span>
                  <span className="owed-proof-band__deps">
                    {deps} dependent{deps === 1 ? "" : "s"}
                  </span>
                </span>
              </button>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
