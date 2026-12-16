package loop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelfCheckWithGitLeanWorkflowsKeepsDrainHookCommand(t *testing.T) {
	f := newFixture(t, true)
	f.gateVerdict()
	workflowsDir := filepath.Join(f.repo, "config", "tillr", "charters", "git-lean", "workflows")
	if err := os.MkdirAll(workflowsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.repo, ".tillr.toml"), []byte("[charter]\nworkflows = \"config/tillr/charters/git-lean/workflows\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := f.runAdapter("self-check")
	if code != ExitPass {
		t.Fatalf("self-check with git-lean workflows failed: code=%d stderr=%s", code, stderr)
	}
	if len(f.calls()) != 0 {
		t.Fatalf("self-check ran stubs: %v", f.calls())
	}
	want := "loop    tillr drain loop --root " + f.repo + " --gate " + shellQuote(programString["gate"]) +
		" --land " + shellQuote(programString["land"]) + " --verdict " + shellQuote(programString["verdict"])
	if !strings.Contains(stdout, want) {
		t.Fatalf("self-check suggested loop command mismatch: want %q in:\n%s", want, stdout)
	}
	if strings.Contains(stdout, "--workflows") {
		t.Fatalf("self-check forwarded --workflows although tillr drain loop does not accept it:\n%s", stdout)
	}
}
