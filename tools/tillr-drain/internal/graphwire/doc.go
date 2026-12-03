// tillr-arch: layer=2 imports=graphpolicy,statedending

// Package graphwire is how tillr-drain writes an item graph: every change goes
// through the tools/tillr/graphstore writer, which enforces the Section 4.3 checks
// of docs/design/tillr-graph-is-the-path.md, and no caller here opens a transaction
// of its own. It records stated endings as claimed-and-ended nodes, applies the pure
// policy function (graphpolicy) through the store, and imports runs recorded before
// the policy function as done nodes in order.
package graphwire
