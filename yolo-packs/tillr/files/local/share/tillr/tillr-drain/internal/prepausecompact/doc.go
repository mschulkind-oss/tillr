// tillr-arch: layer=1 imports=

// Package prepausecompact implements Operating Ruling 3.8 warm-cache pre-pause
// compaction / resume-brief triggering before a lane's 5-minute prompt cache
// expires during long pauses, quota backoffs, or congested gate waits.
package prepausecompact
