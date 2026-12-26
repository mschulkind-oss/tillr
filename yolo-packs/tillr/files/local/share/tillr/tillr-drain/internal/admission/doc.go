// tillr-arch: layer=1 imports=holdlifecycle

// Package admission holds the pure decisions of investigation admission: whether a fault
// creates, joins or is already linked to its investigation item, and which seat works it.
// It does no I/O; the drain gathers the open investigations and writes the result.
package admission
