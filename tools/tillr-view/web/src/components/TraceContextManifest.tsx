import { formatBytesCompact, type TraceContextRead } from "../models/traceTypes";

export interface TraceContextManifestProps {
  reads: TraceContextRead[];
  onJumpToTurn: (turnIndex: number) => void;
}

export function TraceContextManifest({
  reads,
  onJumpToTurn,
}: TraceContextManifestProps) {
  const totalBytes = reads.reduce((acc, r) => acc + r.bytes_read, 0);
  const totalReads = reads.reduce((acc, r) => acc + r.read_count, 0);
  const repeatFiles = reads.filter((r) => r.read_count > 1).length;

  return (
    <section className="trace-panel" aria-label="Context read manifest">
      <div className="trace-panel__head">
        <h2>Context Read Manifest</h2>
        <span className="trace-panel__meta trace-mono">
          {reads.length} {reads.length === 1 ? "file" : "files"} · {totalReads} reads · {formatBytesCompact(totalBytes)}
          {repeatFiles > 0 ? ` · ${repeatFiles} repeat-read` : ""}
        </span>
      </div>

      {reads.length === 0 ? (
        <p className="trace-empty">No file reads detected in this run log.</p>
      ) : (
        <div className="trace-table-wrap">
          <table className="trace-table">
            <thead>
              <tr>
                <th>File Path</th>
                <th>Reads</th>
                <th>Lines Read</th>
                <th>Bytes Read</th>
                <th>% of File</th>
                <th>Tools</th>
                <th>Turns</th>
              </tr>
            </thead>
            <tbody>
              {reads.map((row) => {
                const redundant = row.read_count > 1 || (row.pct_of_file !== null && row.pct_of_file > 100);
                return (
                  <tr key={row.path} data-redundant={redundant ? "true" : undefined}>
                    <td className="trace-mono trace-table__path" title={row.path}>
                      {row.path}
                    </td>
                    <td className="trace-mono trace-table__num">
                      {row.read_count > 1 ? (
                        <span className="trace-badge" data-tone="expensive">{row.read_count}x</span>
                      ) : (
                        "1x"
                      )}
                    </td>
                    <td className="trace-mono trace-table__num">
                      {row.lines_read.toLocaleString()}
                    </td>
                    <td className="trace-mono trace-table__num">
                      {formatBytesCompact(row.bytes_read)}
                    </td>
                    <td className="trace-mono trace-table__num">
                      {row.file_exists && row.pct_of_file !== null ? (
                        <span title={`Current file on disk: ${formatBytesCompact(row.file_size_bytes ?? 0)}`}>
                          {row.pct_of_file.toFixed(0)}%
                        </span>
                      ) : (
                        <span className="trace-muted">not on disk</span>
                      )}
                    </td>
                    <td className="trace-mono">{row.tools.join(", ")}</td>
                    <td className="trace-table__turns">
                      {row.turn_indices.map((ti) => (
                        <button
                          key={ti}
                          type="button"
                          className="trace-turn-chip trace-mono"
                          onClick={() => onJumpToTurn(ti)}
                        >
                          T{ti}
                        </button>
                      ))}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
