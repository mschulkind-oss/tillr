package main

import (
	"fmt"
	"testing"
)

func TestShardRenderPathsBoundsAndCoversEveryPath(t *testing.T) {
	var paths []string
	for i := 0; i < 10; i++ {
		paths = append(paths, fmt.Sprintf("d%d.md", i))
	}
	chunks := shardRenderPaths(paths)
	if len(chunks) != maxRenderShards {
		t.Fatalf("chunks = %d, want %d", len(chunks), maxRenderShards)
	}
	seen := map[string]int{}
	for _, c := range chunks {
		for _, p := range c {
			seen[p]++
		}
	}
	if len(seen) != len(paths) {
		t.Fatalf("covered %d paths, want %d", len(seen), len(paths))
	}
	if got := shardRenderPaths(paths[:1]); len(got) != 1 || len(got[0]) != 1 {
		t.Fatalf("one path should be one chunk, got %v", got)
	}
	if got := shardRenderPaths(paths[:minRenderShardPaths-1]); len(got) != 1 || len(got[0]) != minRenderShardPaths-1 {
		t.Fatalf("small batch (%d paths) should stay in one chunk, got %v", minRenderShardPaths-1, got)
	}
	for _, tc := range []struct {
		count      int
		wantChunks int
	}{
		{count: 3, wantChunks: 1},
		{count: 5, wantChunks: 1},
		{count: 6, wantChunks: 2},
		{count: 7, wantChunks: 3},
		{count: 9, wantChunks: 3},
		{count: 10, wantChunks: maxRenderShards},
	} {
		got := shardRenderPaths(paths[:tc.count])
		if len(got) != tc.wantChunks {
			t.Fatalf("shardRenderPaths(%d paths) = %d chunks, want %d", tc.count, len(got), tc.wantChunks)
		}
		covered := map[string]int{}
		for _, c := range got {
			for _, p := range c {
				covered[p]++
			}
		}
		if len(covered) != tc.count {
			t.Fatalf("shardRenderPaths(%d paths) covered %d paths", tc.count, len(covered))
		}
		for p, n := range covered {
			if n != 1 {
				t.Fatalf("shardRenderPaths(%d paths) duplicated %s (%d times)", tc.count, p, n)
			}
		}
	}
}

func TestMergeRenderRunsJoinsReportsAndKeepsWorstCode(t *testing.T) {
	a := renderRun{code: 0, stdout: []byte(`{"version":"1","findings":[]}`)}
	b := renderRun{code: 1, stdout: []byte(`{"version":"1","findings":[{"file":"x.md","severity":"error","rule":"r","message":"m"}]}`)}
	code, _, _, rep := mergeRenderRuns([]renderRun{a, b})
	if code != 1 || rep == nil || len(rep.Findings) != 1 || rep.Version != "1" {
		t.Fatalf("code=%d rep=%+v", code, rep)
	}
	_, _, _, rep = mergeRenderRuns([]renderRun{a, {code: 2, stdout: []byte("boom")}})
	if rep != nil {
		t.Fatalf("an unreadable chunk must leave the report nil, got %+v", rep)
	}
}
