package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr/record"
)

func TestContextCommandStatusShowAndCompact(t *testing.T) {
	root := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("context_dag = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-qm", "fixture")
	head := git("rev-parse", "HEAD")
	topic := "docs:design-pair:fixture"
	planned := contextdag.PlanNodes(contextdag.RouteInput{RepoRoot: root, ExplicitTags: []string{topic}}, contextdag.DefaultConfig())
	var topicHash string
	for _, node := range planned {
		if node.NodeID == "topic-overview" {
			topicHash = node.ParamsHash
		}
	}
	store := contextdag.NewStore(root)
	if _, err := store.Put(contextdag.Snapshot{NodeID: "topic-overview", Params: map[string]string{"topic": topic}, ParamsHash: topicHash, BaseSHA: head, Body: "exact cached body"}); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := dispatchWithWriters([]string{"context", "status", "--root", root, "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("status code=%d stderr=%s", code, errOut.String())
	}
	var rows []map[string]any
	if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("status rows=%d want 1: %s", len(rows), out.String())
	}
	for _, field := range []string{"node", "params", "base_sha", "commits_behind", "lines_behind", "bytes", "last_compaction", "hit_count", "pass_through_count", "compaction_count"} {
		if _, ok := rows[0][field]; !ok {
			t.Errorf("status JSON missing %q", field)
		}
	}

	out.Reset()
	errOut.Reset()
	if code := dispatchWithWriters([]string{"context", "show", "topic-overview", "--root", root, "--param", "topic=" + topic}, &out, &errOut); code != 0 {
		t.Fatalf("show code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "exact cached body") || !strings.Contains(out.String(), "### Context: topic-overview") {
		t.Fatalf("show did not render cached node: %q", out.String())
	}
	metrics, _, err := store.NodeMetrics("topic-overview", topicHash)
	if err != nil {
		t.Fatal(err)
	}
	if metrics != (contextdag.NodeMetrics{}) {
		t.Fatalf("read-only show mutated node metrics: %+v", metrics)
	}

	out.Reset()
	errOut.Reset()
	if code := dispatchWithWriters([]string{"context", "compact", "topic-overview", "--root", root, "--param", "topic=" + topic, "--json"}, &out, &errOut); code != 0 {
		t.Fatalf("compact code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), `"queued":true`) {
		t.Fatalf("compact was not reported queued: %s", out.String())
	}
}

func TestContextQueryMatchesSeatBundleNode(t *testing.T) {
	root := initContextCommandRepo(t)
	head, err := contextdag.HeadSHA(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	want, err := contextdag.QueryNodeBundle(t.Context(), "classify", contextdag.RouteInput{RepoRoot: root}, contextdag.LeafBuildContract, nil, head, head)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := dispatchWithWriters([]string{"context", "query", contextdag.LeafBuildContract, "--root", root}, &out, &errOut); code != record.ExitOK {
		t.Fatalf("query code=%d stderr=%q", code, errOut.String())
	}
	if got := out.String(); got != want.Rendered {
		t.Fatalf("query output differs from Context DAG entry point:\n got %q\nwant %q", got, want.Rendered)
	}
}

func TestContextQueryRejectsUnknownNodeWithValidIDs(t *testing.T) {
	root := initContextCommandRepo(t)
	var out, errOut bytes.Buffer
	if code := dispatchWithWriters([]string{"context", "query", "missing", "--root", root}, &out, &errOut); code != record.ExitUsage {
		t.Fatalf("unknown query code=%d stderr=%q, want %d", code, errOut.String(), record.ExitUsage)
	}
	got := errOut.String()
	for _, want := range []string{`unknown context node "missing"`, "valid node ids:", contextdag.LeafBuildContract, "topic-overview"} {
		if !strings.Contains(got, want) {
			t.Errorf("unknown query stderr missing %q: %q", want, got)
		}
	}
}

func TestContextQueryTopicOverviewErrors(t *testing.T) {
	root := initContextCommandRepo(t)

	var out, errOut bytes.Buffer
	if code := dispatchWithWriters([]string{"context", "query", "topic-overview", "--root", root}, &out, &errOut); code != record.ExitUsage {
		t.Fatalf("missing topic code=%d stderr=%q, want %d", code, errOut.String(), record.ExitUsage)
	}
	if got := errOut.String(); !strings.Contains(got, "requires --param topic=<tag>") {
		t.Fatalf("missing topic stderr=%q", got)
	}

	out.Reset()
	errOut.Reset()
	if code := dispatchWithWriters([]string{"context", "query", "topic-overview", "--root", root, "--param", "topic=uncached-topic"}, &out, &errOut); code != record.ExitUsage {
		t.Fatalf("uncached topic code=%d stderr=%q, want %d", code, errOut.String(), record.ExitUsage)
	}
	if got := errOut.String(); !strings.Contains(got, `context node "topic-overview" is not cached for params`) {
		t.Fatalf("uncached topic stderr=%q", got)
	}
	if got := errOut.String(); strings.Contains(got, "unknown context node") {
		t.Fatalf("uncached topic returned UnknownNodeError: %q", got)
	}
}

func TestContextCommandRejectsUnknownShowAndInvalidParam(t *testing.T) {
	root := initContextCommandRepo(t)
	var out, errOut bytes.Buffer
	code := dispatchWithWriters([]string{"context", "show", "missing", "--root", root}, &out, &errOut)
	if code != record.ExitUsage {
		t.Fatalf("unknown context show code=%d stderr=%q, want %d", code, errOut.String(), record.ExitUsage)
	}
	if got := errOut.String(); !strings.Contains(got, `context node "missing" is not cached for params`) {
		t.Fatalf("unknown context show stderr=%q", got)
	}
	var badParamErr bytes.Buffer
	if code := dispatchWithWriters([]string{"context", "compact", "missing", "--root", root, "--param", "invalid"}, &bytes.Buffer{}, &badParamErr); code != record.ExitUsage {
		t.Fatalf("invalid --param code=%d, want %d", code, record.ExitUsage)
	}
	if got := badParamErr.String(); !strings.Contains(got, `--param "invalid" must be key=value`) {
		t.Fatalf("invalid --param stderr=%q", got)
	}
}

func TestContextCommandEmptyCache(t *testing.T) {
	root := initContextCommandRepo(t)
	for _, subcommand := range []string{"status", "compact"} {
		t.Run(subcommand, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := dispatchWithWriters([]string{"context", subcommand, "--root", root}, &out, &errOut); code != record.ExitOK {
				t.Fatalf("code=%d stderr=%q", code, errOut.String())
			}
			if errOut.Len() != 0 || !strings.Contains(out.String(), "no cached context nodes") {
				t.Fatalf("stdout=%q stderr=%q", out.String(), errOut.String())
			}
		})
	}
}

func TestContextCommandHelpWritesStdout(t *testing.T) {
	for _, tc := range []struct {
		subcommand string
		synopsis   string
	}{
		{"status", "Usage: tillr-drain context status [flags]"},
		{"show", "Usage: tillr-drain context show <node_id> [flags]"},
		{"query", "Usage: tillr-drain context query <node_id> [flags]"},
		{"compact", "Usage: tillr-drain context compact [<node_id>] [flags]"},
	} {
		t.Run(tc.subcommand, func(t *testing.T) {
			var out, errOut bytes.Buffer
			if code := dispatchWithWriters([]string{"context", tc.subcommand, "--help"}, &out, &errOut); code != record.ExitOK {
				t.Fatalf("code=%d stderr=%q", code, errOut.String())
			}
			for _, want := range []string{tc.synopsis, "Flags:", "-root", "Example:"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("stdout missing %q: %s", want, out.String())
				}
			}
			if errOut.Len() != 0 {
				t.Fatalf("help wrote stderr: %q", errOut.String())
			}
		})
	}
}

func initContextCommandRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("context_dag = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-qm", "fixture")
	return root
}

func TestContextDAGCommandsDisabledByDefault(t *testing.T) {
	root := t.TempDir()
	for _, command := range [][]string{{"status"}, {"show", "topic-overview"}, {"query", "topic-overview"}, {"compact"}} {
		t.Run(command[0], func(t *testing.T) {
			args := append(append([]string{"context"}, command...), "--root", root)
			var output, stderr bytes.Buffer
			if code := dispatchWithWriters(args, &output, &stderr); code != record.ExitUsage || output.Len() != 0 || !strings.Contains(stderr.String(), "set context_dag = true in .tillr.toml") {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, output.String(), stderr.String())
			}
		})
	}
}
