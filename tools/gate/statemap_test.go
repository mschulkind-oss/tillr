package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestStatemapGateRequiresLiveness(t *testing.T) {
	repo, _ := loadTestContext(t)
	cfg, err := settings.Read(repo)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repo, cfg.ChecksDir(), "statemap.json"))
	if err != nil {
		t.Fatal(err)
	}
	var check struct {
		Command []string `json:"command"`
	}
	if err := json.Unmarshal(raw, &check); err != nil || len(check.Command) == 0 {
		t.Fatalf("invalid statemap command: %s (%v)", raw, err)
	}

	// Run the declared command unchanged, including root discovery from tools/statemap.
	root := initTempRepo(t)
	if err := os.CopyFS(filepath.Join(root, "tools/statemap"), os.DirFS(filepath.Join(repo, "tools/statemap"))); err != nil {
		t.Fatal(err)
	}
	const cycle = `machine polling
state pending initial wait owner=worker timeout=1m escalate=done
state done terminal
event poll
  input { Attempts int }
from pending on poll -> pending
`
	run := func(progress string) ([]byte, error) {
		trackFile(t, root, "poll.sm", cycle+progress+"\n")
		cmd := exec.Command(check.Command[0], check.Command[1:]...)
		cmd.Dir = root
		return cmd.CombinedOutput()
	}
	if out, err := run("  bounded Attempts max=3 escalate=done"); err != nil {
		t.Fatalf("bounded wait cycle: %v: %s", err, out)
	}
	if out, err := run("  witness made progress"); err == nil || !strings.Contains(string(out), "SM010") || !strings.Contains(string(out), "poll.sm") {
		t.Fatalf("prose-only wait cycle: want SM010 for poll.sm, got %v: %s", err, out)
	}
}
