// tillr-arch: layer=0 imports=

// Package originreconcile is the pure matching half of origin reconciliation: given the
// external commits fast-forwarded onto trunk, a snapshot of open items, the active inbound
// external ticket links and the items document sync resolved, it decides which items an
// external commit settles (Tier 1 explicit metadata, Tier 2 document-sync attribution) and
// which items it only makes a candidate for (Tier 3 path overlap). It writes no store rows
// and runs no subprocess; the drain reads git and the store and records the decisions.
package originreconcile
