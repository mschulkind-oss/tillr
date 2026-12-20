package extract

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

// The same table runs in tools/tillr-view: both modules classify a shell call alike.
func TestIsSearchShellCommand(t *testing.T) {
	for command, want := range map[string]bool{
		"uvx vantage-check docs/design/x.md":                false,
		"git status --short":                                false,
		"cd tools && git diff --stat":                       false,
		"git add -A && git commit -m x":                     false,
		"rg 'foo' tools":                                    true,
		"go test ./...":                                     true,
		"git status && rg foo":                              true,
		"git log --oneline":                                 true,
		"":                                                  false,
		"uvx vantage-check a.md | tail -3":                  true,
		"cd tools/tillr-gate && go run . check docs":        true,
		"tools/gate/repo-gate docs/x.md":                    false,
		"go run -C tools/tillr ./cmd/tillr-docs-check docs": false,
		"just fast-checks":                                  false,
		"just format":                                       false,
		"just pack-sync":                                    false,
		"git hash-object -w x":                              false,
		"just format && rg foo":                             true,
		"git hash-object x && go test ./...":                true,
		"tools/gate/repo-gate && git status":                false,
		"just fast-checks; cd tools && git diff":            false,
		"just pack-sync-extra":                              true,
	} {
		if got := IsSearchShellCommand(command); got != want {
			t.Errorf("IsSearchShellCommand(%q) = %v, want %v", command, got, want)
		}
	}
}

func TestParentCallsCountsEachCallOnceAndSkipsSubagents(t *testing.T) {
	pi := `{"type":"message_update","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"read","arguments":{"path":"a"}}]}}
{"type":"message_end","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"read","arguments":{"path":"a"}},{"type":"toolCall","id":"c2","name":"bash","arguments":{"command":"rg x ."}},{"type":"toolCall","id":"c3","name":"bash","arguments":{"command":"git status"}}]}}
{"type":"agent_end","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"toolCall","id":"c2","name":"bash","arguments":{"command":"rg x ."}},{"type":"toolCall","id":"c4","name":"read","arguments":{}}]}]}
`
	records, _ := Records(pi)
	if reads, search := ParentCalls(records); reads != 2 || search != 1 {
		t.Fatalf("pi: reads=%d search=%d", reads, search)
	}
	claude := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"a"}},{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"find . -name x"}}]}}
{"type":"assistant","parent_tool_use_id":"t9","message":{"role":"assistant","content":[{"type":"tool_use","id":"s1","name":"Bash","input":{"command":"rg y"}},{"type":"tool_use","id":"s2","name":"Read","input":{}}]}}
`
	records, _ = Records(claude)
	if reads, search := ParentCalls(records); reads != 1 || search != 1 {
		t.Fatalf("claude: reads=%d search=%d", reads, search)
	}
}

func TestReportCLIWritesParentCallCountsBesideUsageDetails(t *testing.T) {
	stream := `{"type":"assistant","message":{"id":"m1","role":"assistant","model":"claude-x","usage":{"input_tokens":1,"output_tokens":1},"content":[{"type":"tool_use","id":"t1","name":"Read","input":{}},{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"rg q"}},{"type":"text","text":"RESULT: done"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"RESULT: done","usage":{"input_tokens":1,"output_tokens":1}}
`
	dir := t.TempDir()
	out := dir + "/report.md"
	var stdout, stderr strings.Builder
	RunCLI([]string{"--dialect", "claude", "--backend", "claude", "--exit-code", "0", "--out", out}, strings.NewReader(stream), &stdout, &stderr)
	details := readUsageDetails(t, out+".usage.json")
	if details == nil || details.ParentReadCalls == nil || *details.ParentReadCalls != 1 || details.ParentSearchBashCalls == nil || *details.ParentSearchBashCalls != 1 {
		t.Fatalf("details: %+v stderr=%s", details, stderr.String())
	}
	var _ *run.UsageDetails = details
}

func readUsageDetails(t *testing.T, path string) *run.UsageDetails {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var d *run.UsageDetails
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatal(err)
	}
	return d
}
