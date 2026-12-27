// tillr-arch: layer=0 imports=

// Package evidencenorm normalizes a check's or a node's evidence text so that two runs
// that failed the same way compare equal: the evidence key of an ending
// (docs/design/tillr-graph-is-the-path.md, Section 7) and the legacy drain's repeat rule
// both read it. It is layer 0 so that graphpolicy and runhistory share it without
// importing each other.
package evidencenorm
