// tillr-arch: layer=0 imports=

// Package originwatch supervises origin-watch children and owns the pure pending
// origin-sync state machine. The drain supplies the wake and Git side effects.
//
// The package has three parts:
//
//   - Classify compares local trunk with FETCH_HEAD using ancestry results the
//     drain obtains from Git, and returns already-contained, fast-forward, or
//     diverged. It runs no Git commands itself.
//   - PendingMachine holds the pending origin-sync generation. It coalesces
//     bursts of origin events into one attempt, tracks follow-up events that
//     arrive while a fetch is in flight, and schedules retries with exponential
//     backoff from 5s up to 300s (see DefaultBackoff).
//   - Supervisor runs one tillr-bridge origin-watch child per configured entry
//     in its own process group, restarts failed children, reports their
//     telemetry, and terminates every child group when closed.
package originwatch
