package run

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// NodeStartHeadFile names the file, in a run's durable directory, that records the commit a
// conflict-answer node's session started on. See the conflict-answer finish-guard design (D-CAFG1).
const NodeStartHeadFile = "node-start-head"

// writeNodeStartHead records `git rev-parse HEAD` of workDir in durableDir once per run, for
// conflict-answer contracts only. A resumed session keeps the commit its first session wrote.
// When workDir is not a Git worktree or HEAD cannot be read, no file is written and the run
// continues; the guards then report the commit answer as uncheckable.
func writeNodeStartHead(durableDir, workDir, contract string) {
	if contract == "" {
		return
	}
	var c struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(contract), &c); err != nil || c.Kind != "conflict-answer" {
		return
	}
	path := filepath.Join(durableDir, NodeStartHeadFile)
	if _, err := os.Stat(path); err == nil {
		return
	}
	out, err := exec.Command("git", "-C", workDir, "rev-parse", "HEAD").Output()
	if err != nil {
		return
	}
	head := strings.TrimSpace(string(out))
	if head == "" {
		return
	}
	_ = os.WriteFile(path, []byte(head+"\n"), 0o644)
}
