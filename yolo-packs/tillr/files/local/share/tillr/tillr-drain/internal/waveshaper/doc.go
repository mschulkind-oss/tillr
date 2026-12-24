// tillr-arch: layer=0 imports=

// Package waveshaper holds the wave-shaper contract that does not depend on any other part of
// the periodic wave-shaper: the frozen snapshot a session reads, the fingerprint that marks an
// item's edits, the strict JSON report the session writes and the parser that accepts or drops
// each hint, the session's brief, and the drain.wave-shaped event kind. It runs no session and
// writes no event; the drain loop does both.
package waveshaper
