import type { TraceRelatedItem, TraceSplitInfo } from "../models/traceTypes";

export interface TraceSplitBannerProps {
  splitInfo: TraceSplitInfo;
  onSelectItem: (itemId: string) => void;
}

function RelatedLinkList({
  label,
  items,
  onSelectItem,
}: {
  label: string;
  items: TraceRelatedItem[];
  onSelectItem: (itemId: string) => void;
}) {
  if (items.length === 0) return null;
  return (
    <div className="trace-split__group">
      <span className="trace-split__label">{label}:</span>
      <ul className="trace-split__links">
        {items.map((rel) => (
          <li key={`${label}-${rel.item_id}`}>
            <a
              href={`/trace/${encodeURIComponent(rel.item_id)}`}
              className="trace-split__link"
              onClick={(e) => {
                e.preventDefault();
                onSelectItem(rel.item_id);
              }}
            >
              <span className="trace-mono">{rel.item_id}</span>
              {rel.label ? <span className="trace-muted">({rel.label})</span> : null}
              {rel.title && rel.title !== rel.item_id ? (
                <span className="trace-split__link-title">{rel.title}</span>
              ) : null}
              {rel.state ? (
                <span className="trace-badge" data-tone="neutral">{rel.state}</span>
              ) : null}
            </a>
          </li>
        ))}
      </ul>
    </div>
  );
}

export function TraceSplitBanner({ splitInfo, onSelectItem }: TraceSplitBannerProps) {
  const hasAny =
    splitInfo.is_parent ||
    splitInfo.is_child ||
    splitInfo.children.length > 0 ||
    splitInfo.blocked_by.length > 0 ||
    splitInfo.blocks.length > 0;

  if (!hasAny) return null;

  return (
    <section className="trace-split" aria-label="Split and related items">
      <div className="trace-split__head">
        <strong>Split &amp; Related Items</strong>
        <span className="trace-split__notice">
          {splitInfo.note ||
            "Multi-item split-graph view is not yet built in v1; click any linked item to inspect its trace and cost individually."}
        </span>
      </div>
      <div className="trace-split__body">
        {splitInfo.parent ? (
          <RelatedLinkList
            label="Split parent"
            items={[splitInfo.parent]}
            onSelectItem={onSelectItem}
          />
        ) : null}
        <RelatedLinkList
          label={`Split children (${splitInfo.children.length})`}
          items={splitInfo.children}
          onSelectItem={onSelectItem}
        />
        <RelatedLinkList
          label="Blocked by"
          items={splitInfo.blocked_by}
          onSelectItem={onSelectItem}
        />
        <RelatedLinkList
          label="Blocks"
          items={splitInfo.blocks}
          onSelectItem={onSelectItem}
        />
      </div>
    </section>
  );
}
