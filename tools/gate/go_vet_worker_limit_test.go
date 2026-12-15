package main

import (
	"runtime"
	"testing"
)

// This test intentionally does not run in parallel: GOMAXPROCS is process-global.
func TestGoVetWorkerLimitHonorsGOMAXPROCS(t *testing.T) {
	previous := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })

	for _, tc := range []struct {
		count int
		want  int
	}{
		{count: 8, want: 2},
		{count: 1, want: 1},
		{count: 0, want: 0},
	} {
		if got := goVetWorkerLimit(tc.count); got != tc.want {
			t.Errorf("goVetWorkerLimit(%d) = %d, want %d with GOMAXPROCS=2", tc.count, got, tc.want)
		}
	}
}
