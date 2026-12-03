// tillr-arch: layer=0 imports=

// Package depnotice implements the runtime half of
// docs/design/tillr-document-dependencies-and-question-blockers.md Section 4 (D-DDQ3
// and OQ-DDQ1 Option A): O(changed files) trunk-diff detection via git diff-tree,
// substantive change filtering, deduplicated notice emission, and passive brief
// delivery/acknowledgment on design and plan runs without holding or waking items.
package depnotice
