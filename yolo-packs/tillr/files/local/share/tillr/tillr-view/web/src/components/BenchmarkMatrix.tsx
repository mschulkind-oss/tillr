// The case-by-model matrix: cases are rows, candidates are columns. Each cell is triple-
// encoded by colour (a class), word and symbol; a click opens the drill-down.

import { CELL_SYMBOL, classifyCell, type BenchCandidateRef, type BenchMatrixRow } from "../models/benchmarks";

export function BenchmarkMatrix({ runId, candidates, cases, disagreementsOnly, selected, onSelect }: {
  runId: string;
  candidates: BenchCandidateRef[];
  cases: BenchMatrixRow[];
  disagreementsOnly: boolean;
  selected?: { caseIndex: number; candidate: number };
  onSelect: (caseIndex: number, candidate: number) => void;
}) {
  const rows = disagreementsOnly ? cases.filter(row => row.disagreement) : cases;
  return (
    <table className="bench-matrix" aria-label="Case by model matrix" data-run={runId}>
      <thead>
        <tr>
          <th scope="col">Case</th>
          <th scope="col">Ground truth</th>
          {candidates.map(c => <th scope="col" key={c.index}>{c.label}</th>)}
        </tr>
      </thead>
      <tbody>
        {rows.length === 0 ? (
          <tr><td colSpan={candidates.length + 2}>{disagreementsOnly ? "No disagreements in this run." : "No cases recorded."}</td></tr>
        ) : rows.map(row => (
          <tr key={row.case_index} data-disagreement={row.disagreement ? "true" : "false"}>
            <th scope="row">{row.item_id || `case ${row.case_index}`}</th>
            <td>{row.ground_truth_class || "unrecorded"}</td>
            {candidates.map(c => {
              const cell = row.cells.find(x => x.candidate_index === c.index);
              const kind = classifyCell(cell);
              const active = selected?.caseIndex === row.case_index && selected?.candidate === c.index;
              return (
                <td key={c.index}>
                  <button
                    type="button"
                    className={`bench-cell bench-cell--${kind.toLowerCase()}`}
                    aria-pressed={active}
                    aria-label={`case ${row.case_index}, ${c.label}: ${kind}`}
                    onClick={() => onSelect(row.case_index, c.index)}
                  >
                    <span aria-hidden="true">{CELL_SYMBOL[kind]}</span> {kind}
                  </button>
                </td>
              );
            })}
          </tr>
        ))}
      </tbody>
    </table>
  );
}
