// tillr-arch: layer=0 imports=

// Package trunkclaim is the read-only closing check behind an already-on-trunk
// claim: the brief a verifier is given, and the reading of the verdict it writes.
// A worker or a conflict-answering seat that says the trunk already satisfies an
// item never closes it; this check does, only when every criterion is met.
package trunkclaim
