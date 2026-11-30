// tillr-arch: layer=0 imports=

// Package competition holds the loop-free domain logic of multi-agent competitions: the
// bounded "bundle" directory output a competition entrant writes, its manifest check and
// its canonical digest, and the competition store DDL and event registration. It never
// imports the drain package.
package competition
