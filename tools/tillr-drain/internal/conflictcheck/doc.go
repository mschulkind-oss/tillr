// tillr-arch: layer=3 imports=splitclosing

// Package conflictcheck validates the `check` stage's artifacts/verdict for the
// conflict-answer@v1 workflow, detects whether a conflict answer's added lines cite
// repository code or configuration, renders contradictions as a deterministic table,
// and computes the wording-independent repeat key: Sections 3.2, 3.3 and 4.3 of
// docs/reference/tillr-conflict-answer-check.md.
package conflictcheck
