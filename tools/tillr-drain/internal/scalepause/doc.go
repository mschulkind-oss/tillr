// Package scalepause holds the stored state behind `tillr drain scale`: the durable
// scale-pause hold for workers paused when a pool target is lowered with --pause (a hold
// parallel to quota_pauses), the pause request awaiting a loop pass, and the target each
// pool's loop last acknowledged. The loop decides when to pause and resume; this package
// only reads and writes the rows and counts running workers per pool.
//
// tillr-arch: layer=2 imports=storelog
package scalepause
