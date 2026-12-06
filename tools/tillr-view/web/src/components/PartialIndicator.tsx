import type { EpistemicState } from "../models/types";
import { isObserved } from "./EpistemicBadge";

const DEFAULT_REASON =
  "Partial or estimated: some records in this window are incomplete or inferred rather than directly observed.";

const STATE_REASONS: Record<string, string> = {
  derived_clock: "Estimated clock: inferred from a file mtime or parent span rather than directly recorded.",
  unobserved_seam: "Partial record: no emitter recorded this interval, so its contents are unknown.",
  unreadable: "Partial record: an existing record could not be read.",
  absent: "Partial record: no writer produced this record.",
  lane_copy: "Estimated record: read from a mutable lane copy rather than a preserved snapshot.",
  no_clock: "Partial record: no timestamp was recorded for this entry.",
  derived: "Estimated value: computed from recorded intervals rather than written as a single figure.",
  lower_bound: "Estimated lower bound: at least this much was recorded; the true figure may be higher.",
};

export interface PartialIndicatorProps {
  /** Whether the value is partial/estimated. Defaults to true when rendered directly,
   * or follows `state` when `state` is provided and `partial` is omitted. */
  partial?: boolean;
  /** Optional Tier 2 epistemic state collapsed into the single Tier 1 indicator. */
  state?: EpistemicState | string;
  /** Optional custom hover explanation. */
  reason?: string;
  /** Display style: `tilde` renders `~`, `chip` renders a muted chip (`~` or custom label). */
  variant?: "tilde" | "chip";
  /** Optional short label inside the indicator (defaults to `~`). */
  label?: string;
}

/**
 * Tier 1 collapsed provenance indicator (D-OCR4). Collapses the seven-state
 * epistemic taxonomy into one muted partial/estimated marker with a hover
 * explanation; full seven-state `EpistemicBadge` badges continue rendering in Tier 2.
 */
export function PartialIndicator({
  partial,
  state,
  reason,
  variant = "chip",
  label = "~",
}: PartialIndicatorProps) {
  const isPartial = partial ?? (state !== undefined ? !isObserved(state) : true);
  if (!isPartial) return null;

  const explanation =
    reason ??
    (state !== undefined ? STATE_REASONS[state] : undefined) ??
    DEFAULT_REASON;

  return (
    <span
      className={`partial-indicator partial-indicator--${variant}`}
      data-partial="true"
      data-epistemic-collapsed={state}
      title={explanation}
      aria-label={explanation}
    >
      {label}
    </span>
  );
}
