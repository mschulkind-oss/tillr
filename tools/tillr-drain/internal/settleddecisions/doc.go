// tillr-arch: layer=0 imports=

// Package settleddecisions builds the closed index of settled decisions that
// docs/design/tillr-settled-decision-conflicts.md Section 4.1 (D-SDC4) checks a
// worker's cited decision IDs against, and matches candidate tokens to it. It reads
// only values handed to it (store rows and Markdown bytes), so it holds no store or
// git access.
package settleddecisions
