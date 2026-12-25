// tillr-arch: layer=0 imports=

// Package originreconcile settles open items against external origin commits: first-parent
// trunk commits this drain did not land itself. Match is the pure half. Given the external
// commits, a snapshot of open items, the active inbound external ticket links and the items
// document sync resolved, it decides which items an external commit settles (Tier 1 explicit
// metadata, Tier 2 document-sync attribution) and which items it only makes a candidate for
// (Tier 3 path overlap). Run is the pass around it: it walks the trunk from the durable
// cursor to the tip and records the decisions. The package itself runs no subprocess and
// writes no store row; both reach it through Effects, which the drain implements.
package originreconcile
