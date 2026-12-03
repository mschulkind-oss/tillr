import { vantageLink } from "../models/document";
import type { BlockerEntry, DependencyNotice } from "../models/types";

export function BlockerBadge({
  entry,
  baseUrl,
}: {
  entry: BlockerEntry;
  baseUrl: string;
}) {
  if (typeof entry === "string") {
    return (
      <span
        className="chip blocker-chip blocker-chip--legacy"
        data-blocker-kind="legacy"
        title={`legacy blocker: ${entry}`}
      >
        {entry}
      </span>
    );
  }
  if (entry.kind === "target") {
    const doc = entry.target ?? "";
    const fragment = entry.fragment ?? "";
    const label = entry.display || (fragment ? `${doc}#${fragment}` : doc);
    const href = doc ? vantageLink(baseUrl, doc, fragment) : "";
    if (baseUrl.trim() === "" || href === "") {
      return (
        <span
          className="chip blocker-chip blocker-chip--target question__link question__link--inert"
          aria-disabled="true"
          data-blocker-kind="target"
          data-href={href || undefined}
          title={
            href
              ? `${href} — no Vantage base URL is configured, so this link goes nowhere`
              : label
          }
        >
          {label}
        </span>
      );
    }
    return (
      <a
        className="chip blocker-chip blocker-chip--target question__link"
        href={href}
        data-blocker-kind="target"
        data-href={href}
        target="_blank"
        rel="noreferrer"
        title={`blocked on ${label} — open in Vantage: ${href}`}
      >
        {label}
      </a>
    );
  }
  if (entry.kind === "external") {
    const label = entry.display || entry.name || "";
    return (
      <span
        className="chip blocker-chip blocker-chip--external"
        data-blocker-kind="external"
        title={`external condition: ${label}`}
      >
        external: {label}
      </span>
    );
  }
  const label = entry.display || entry.name || "unknown blocker";
  return (
    <span
      className="chip blocker-chip blocker-chip--unknown"
      data-blocker-kind={entry.kind || "unknown"}
      title={label}
    >
      {label}
    </span>
  );
}

export function BlockerList({
  blockers,
  baseUrl,
  label = "blocked on:",
}: {
  blockers?: BlockerEntry[];
  baseUrl: string;
  label?: string;
}) {
  if (!blockers || blockers.length === 0) return null;
  if (blockers.every((entry) => typeof entry === "string")) {
    return (
      <span className="question__leaning">
        {label} {(blockers as string[]).join(", ")}
      </span>
    );
  }
  return (
    <span className="blocker-list">
      <span className="blocker-list__label">{label}</span>{" "}
      {blockers.map((entry, idx) => (
        <BlockerBadge
          key={
            typeof entry === "string"
              ? `s:${entry}:${idx}`
              : `${entry.kind}:${entry.display}:${idx}`
          }
          entry={entry}
          baseUrl={baseUrl}
        />
      ))}
    </span>
  );
}

export function CycleDiagnostic({ cyclePath }: { cyclePath?: string[] }) {
  if (!cyclePath || cyclePath.length === 0) return null;
  return (
    <div className="dependency-diagnostic dependency-diagnostic--cycle" role="note">
      <span className="chip dependency-diagnostic__badge">cycle</span>{" "}
      <code>{cyclePath.join(" -> ")}</code>
    </div>
  );
}

export function MissingTargetDiagnostic({
  missingTarget,
}: {
  missingTarget?: string;
}) {
  if (!missingTarget) return null;
  return (
    <div className="dependency-diagnostic dependency-diagnostic--missing" role="note">
      <span className="chip dependency-diagnostic__badge">missing target</span>{" "}
      <code>{missingTarget}</code>
    </div>
  );
}

export function DependencyNoticesList({
  notices,
}: {
  notices?: DependencyNotice[];
}) {
  if (!notices || notices.length === 0) return null;
  return (
    <div className="dependency-notices" aria-label="Dependency notices">
      {notices.map((notice) => (
        <div key={notice.notice_id} className="dependency-notice" role="note">
          <span className="chip dependency-notice__badge">advisory</span>{" "}
          <span>
            dependency <code>{notice.dependency_doc}</code> changed at{" "}
            <code>{notice.trunk_sha.slice(0, 7)}</code>
            {notice.summary ? ` — ${notice.summary}` : ""}
          </span>
        </div>
      ))}
    </div>
  );
}
