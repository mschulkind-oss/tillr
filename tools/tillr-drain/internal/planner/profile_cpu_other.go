//go:build !aix && !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !solaris

package planner

// processCPUNS returns zero on platforms without the Unix process-rusage source.
// PlanProfile labels per-process CPU as unsupported when this stays zero.
func processCPUNS() uint64 { return 0 }
