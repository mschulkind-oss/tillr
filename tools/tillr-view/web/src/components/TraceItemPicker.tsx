import {
  formatEstUSD,
  formatTraceDuration,
  type TraceItemRow,
  type TraceSortKey,
} from "../models/traceTypes";

export interface TraceItemPickerProps {
  items: TraceItemRow[];
  totalCount: number;
  selectedItemId: string | null;
  sort: TraceSortKey;
  query: string;
  loading: boolean;
  error: Error | null;
  onSelect: (itemId: string) => void;
  onSortChange: (sort: TraceSortKey) => void;
  onQueryChange: (q: string) => void;
}

const SORT_OPTIONS: ReadonlyArray<{ key: TraceSortKey; label: string }> = [
  { key: "cost", label: "Highest Est. Cost" },
  { key: "slowest", label: "Slowest" },
  { key: "recent", label: "Most Recent" },
];

export function TraceItemPicker({
  items,
  totalCount,
  selectedItemId,
  sort,
  query,
  loading,
  error,
  onSelect,
  onSortChange,
  onQueryChange,
}: TraceItemPickerProps) {
  return (
    <aside id="trace-item-picker" className="trace-picker" aria-label="Items sorted by spend and duration">
      <div className="trace-picker__head">
        <div className="trace-picker__title-row">
          <h2>Items</h2>
          <span className="trace-picker__count">{totalCount} with runs</span>
        </div>
        <input
          type="search"
          className="trace-picker__search"
          placeholder="Filter by item id or title…"
          aria-label="Search trace items"
          value={query}
          onChange={(e) => onQueryChange(e.target.value)}
        />
        <div className="trace-picker__sorts" role="group" aria-label="Sort items">
          {SORT_OPTIONS.map((opt) => (
            <button
              key={opt.key}
              type="button"
              className="trace-pill-btn"
              data-active={sort === opt.key ? "true" : undefined}
              onClick={() => onSortChange(opt.key)}
            >
              {opt.label}
            </button>
          ))}
        </div>
      </div>

      {error ? (
        <p role="alert" className="trace-empty">
          Could not load items: {error.message}
        </p>
      ) : loading && items.length === 0 ? (
        <p className="trace-empty">Loading item spend…</p>
      ) : items.length === 0 ? (
        <p className="trace-empty">No items match this filter.</p>
      ) : (
        <ul className="trace-picker__list">
          {items.map((row) => {
            const active = row.item_id === selectedItemId;
            const highExpensive = row.expensive_cost_share >= 50;
            return (
              <li key={row.item_id}>
                <button
                  type="button"
                  className="trace-picker__row"
                  data-selected={active ? "true" : undefined}
                  aria-current={active ? "true" : undefined}
                  onClick={() => onSelect(row.item_id)}
                >
                  <div className="trace-picker__row-top">
                    <span className="trace-mono trace-picker__id">{row.item_id}</span>
                    <span className="trace-picker__cost">
                      <span className="trace-est-tag">est.</span> {formatEstUSD(row.est_cost_usd)}
                    </span>
                  </div>
                  <div className="trace-picker__row-title">{row.title || row.item_id}</div>
                  <div className="trace-picker__row-meta">
                    <span className="trace-badge" data-tone={highExpensive ? "expensive" : "cheap"}>
                      {row.expensive_cost_share.toFixed(0)}% exp
                    </span>
                    <span className="trace-mono">{formatTraceDuration(row.wall_ms)}</span>
                    <span>{row.run_count} {row.run_count === 1 ? "run" : "runs"}</span>
                    <span>{row.state}</span>
                    {(row.is_split_parent || row.is_split_child) ? (
                      <span className="trace-badge" data-tone="neutral">
                        {row.is_split_parent ? `split (${row.split_child_count})` : "split child"}
                      </span>
                    ) : null}
                  </div>
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </aside>
  );
}
