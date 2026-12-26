// tillr-arch: layer=0 imports=

// Package backgroundtask runs report-only and housekeeping work for tillr-drain
// off the synchronous dispatch path: single-flight, overlap-dropping, and joined
// when the loop exits.
package backgroundtask
