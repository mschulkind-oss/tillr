package shards

import (
	"runtime"
	"testing"
)

func TestShardWorkerLimit(t *testing.T) {
	previous := runtime.GOMAXPROCS(0)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	tests := []struct {
		procs, count, want int
	}{
		{1, 1, 1}, {1, 2, 1}, {1, 4, 1}, {1, 8, 1},
		{2, 1, 2}, {2, 2, 2}, {2, 4, 2}, {2, 8, 2},
		{4, 1, 4}, {4, 2, 4}, {4, 4, 4}, {4, 8, 4},
		{8, 1, 4}, {8, 2, 4}, {8, 4, 4}, {8, 8, 8}, {8, 12, 8},
	}
	for _, tc := range tests {
		runtime.GOMAXPROCS(tc.procs)
		if got := shardWorkerLimit(tc.count); got != tc.want {
			t.Errorf("shardWorkerLimit(%d) with GOMAXPROCS=%d = %d, want %d", tc.count, tc.procs, got, tc.want)
		}
	}
}
