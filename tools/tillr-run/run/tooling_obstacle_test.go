package run

import (
	"strings"
	"testing"
)

func TestToolingObstacleCommandProblem(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		bad     bool
	}{
		{"item scratch", `go test .tillr/items/item-a/scratch/run-1/artifact`, true},
		{"lane scratch", `.tillr/lanes/lane-a/scratch/check --verbose`, true},
		{"dot relative", `tool ./.tillr/items/item-a/scratch/run-1`, true},
		{"cleaned dot dot", `cd a/../.tillr/lanes/lane-a/nested/../scratch/run-1 && check`, true},
		{"absolute", `/workspace/.tillr/items/item-a/scratch/run-1/check`, true},
		{"quoted path", `tool ".tillr/items/item a/scratch/output.json"`, true},
		{"single quoted path", `tool '.tillr/lanes/lane-a/scratch/output file'`, true},
		{"concatenated quote path", `tool .tillr/items/"item-a"/scratch/output`, true},
		{"environment assignment", `env CACHE=.tillr/items/item-a/scratch/cache go test ./...`, true},
		{"option assignment", `tool --cache=.tillr/lanes/lane-a/scratch/cache`, true},
		{"cd command", `cd .tillr/items/item-a/scratch && ./check`, true},
		{"shell command", `sh -c "cd .tillr/lanes/lane-a/scratch && ./check"`, true},
		{"nested shell command", `bash -lc 'sh -c "tool /workspace/.tillr/items/x/scratch/a"'`, true},
		{"repo relative", `go test ./tools/tillr-drain/...`, false},
		{"path command", `go test ./...`, false},
		{"tillr store", `tillr-store query .tillr/state.db`, false},
		{"non lane tillr item path", `cat .tillr/items/item-a/notes.txt`, false},
		{"scratch word", `grep scratch docs/reference/*.md`, false},
		{"scratch suffix word", `tool path/to/notescratch.txt`, false},
		{"scratch prefix word", `tool scratchpad/output`, false},
		{"cleaned out of scratch", `tool .tillr/items/item-a/scratch/../output.txt`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problem := ToolingObstacleCommandProblem(tt.command)
			if tt.bad && problem == "" {
				t.Fatalf("ToolingObstacleCommandProblem(%q) accepted lane-local scratch", tt.command)
			}
			if !tt.bad && problem != "" {
				t.Fatalf("ToolingObstacleCommandProblem(%q) = %q", tt.command, problem)
			}
			if tt.bad && (!strings.Contains(problem, "fresh repo worktree") || !strings.Contains(problem, "lane-local scratch path")) {
				t.Fatalf("problem is not explanatory: %q", problem)
			}
		})
	}
}

func TestToolingObstacleCommandProblemRejectsMalformedQuoting(t *testing.T) {
	problem := ToolingObstacleCommandProblem(`sh -c "cd .tillr/items/item-a/scratch`)
	if problem == "" || !strings.Contains(problem, "fresh repo worktree") || !strings.Contains(problem, "shell words") {
		t.Fatalf("malformed command problem = %q", problem)
	}
}
