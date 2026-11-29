// tillr-arch: layer=1 imports=

// Package evidencebrief stages a run's evidence snapshot (design D-ER4): the
// per-run file named by TILLR_EVIDENCE_FILE with size-capped failure logs
// beside it, the trust wording and digest a brief carries in "Facts carried",
// and the rewrite of whole-suite verification lines (design D-ER7).
package evidencebrief
