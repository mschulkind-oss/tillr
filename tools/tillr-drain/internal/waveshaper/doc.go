// tillr-arch: layer=0 imports=

// Package waveshaper holds the wave-shaper contract that does not depend on any other part of
// the periodic wave-shaper: the frozen snapshot a session reads, the fingerprint that marks an
// item's edits, the strict JSON report the session writes and the parser that accepts or drops
// each hint, the session's brief, and the drain.wave-shaped event kind. It also holds the config
// file and its defaults, the attempt payload that Record appends and Latest reads back, the
// failure count and due-time rule that decide when a run starts, the item text reader a snapshot
// is built from, and the expiry filter that decides which stored hints a planner may still apply.
// It runs no session, starts no actor and writes no event on its own; the drain loop does those.
package waveshaper
