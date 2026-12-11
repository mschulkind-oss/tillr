// tillr-arch: layer=1 imports=

// Package loopmem bounds the memory the drain loop holds: it prunes in-memory maps of
// entries for runs and items that have ended, sets a soft Go memory limit when the
// operator set none, and decides when idle heap is worth returning to the OS.
package loopmem
