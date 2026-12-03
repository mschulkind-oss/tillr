package flowgraph

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
)

const workflowFixture = `{"name":"scout-then-build","version":1,"stages":[{"id":"scout","kind":"agent","seat":"scout","access":"read_only"},{"id":"work","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"scout","to_node":"work"}]}`

const namedWorkflow = `{"name":"scout-then-build","version":1,"stages":[{"id":"first","kind":"agent","seat":"scout","access":"read_only","outputs":{"findings":"json"}},{"id":"second","kind":"agent","seat":"scout","access":"read_only","outputs":{"findings":"markdown"}},{"id":"work","kind":"agent","seat":"build","access":"write","inputs":{"evidence":"json"}}],"edges":[{"from_node":"first","to_node":"second"},{"from_node":"second","to_node":"work"},{"from_node":"first","from_output":"findings","to_node":"work","to_input":"evidence"}]}`

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing %s failed: %v", path, err)
	}
}

// runGit runs git in dir with the ambient repository variables cleared, so a test run
// from inside a git hook never writes to the surrounding repository.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "GIT_") {
			continue
		}
		env = append(env, entry)
	}
	cmd.Env = append(env,
		"GIT_AUTHOR_NAME=tillr", "GIT_AUTHOR_EMAIL=tillr@example.invalid",
		"GIT_COMMITTER_NAME=tillr", "GIT_COMMITTER_EMAIL=tillr@example.invalid",
		"GIT_CEILING_DIRECTORIES="+filepath.Dir(dir))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// expansionFile writes one nested workflow definition and tracks it, the way an
// expansion reference must be tracked to resolve.
func expansionFile(t *testing.T, root, name, body string) {
	t.Helper()
	writeFile(t, filepath.Join(root, "config/tillr/workflows", name+"@v1.json"), `{"name":"`+name+`","version":1,`+body+`}`)
	runGit(t, root, "add", "config/tillr/workflows")
}

// workflowRoot returns a committed scratch repository holding the scout-then-build
// workflow and a policy that maps its seats, with no loop around it.
func workflowRoot(t *testing.T) (string, *policy.Policy) {
	t.Helper()
	root := t.TempDir()
	runGit(t, root, "init", "-q", "-b", "main")
	writeFile(t, filepath.Join(root, "config/tillr/workflows/scout-then-build@v1.json"), workflowFixture)
	writeFile(t, filepath.Join(root, "briefs/item-a.md"), "# Task\nBuild a result.\n")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-qm", "workflow fixture")
	return root, &policy.Policy{Seats: map[string]string{"scout": "fixture", "build": "fixture"}}
}
