// Package alertroute files one deduplicated investigation/fix queue item for each
// resolved watch alert that nobody investigated and no item answers, so every
// raised alert reaches the active queue instead of a dead ledger (OQ-TWAF2).
//
// tillr-arch: layer=0
package alertroute
