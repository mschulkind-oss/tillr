package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func endingTestContract(t *testing.T, kind string, required []string, artifacts []string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"kind":               kind,
		"required_tools":     required,
		"required_artifacts": artifacts,
		"max_nudges":         2,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TILLR_NODE_ENDING_CONTRACT", string(raw))
}

func endingTestCall(t *testing.T, contract *nodeEndingContract, durable, name string, args map[string]any) map[string]any {
	t.Helper()
	return callNodeEndingTool(map[string]any{"name": name, "arguments": args}, durable, contract)
}

func endingTestIsError(result map[string]any) bool {
	isErr, _ := result["isError"].(bool)
	return isErr
}

func endingTestRecord(t *testing.T, durable string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(durable, "ending.json"))
	if err != nil {
		t.Fatalf("ending.json: %v", err)
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestEndingVerdictAcceptsDoneAndRecordsIt(t *testing.T) {
	t.Chdir(t.TempDir())
	durable := t.TempDir()
	endingTestContract(t, "verdict", []string{"verdict", "obstacle"}, nil)
	contract, err := readNodeEndingContract()
	if err != nil || contract == nil {
		t.Fatalf("readNodeEndingContract = %v, %v", contract, err)
	}

	result := endingTestCall(t, contract, durable, "verdict", map[string]any{"result": "done", "summary": "all good"})
	if endingTestIsError(result) {
		t.Fatalf("verdict done refused: %v", result)
	}
	record := endingTestRecord(t, durable)
	if record["result"] != "done" || record["summary"] != "all good" || record["kind"] != "verdict" {
		t.Fatalf("ending record = %v", record)
	}
}

func TestEndingVerdictRejectsUnknownResult(t *testing.T) {
	t.Chdir(t.TempDir())
	durable := t.TempDir()
	endingTestContract(t, "verdict", []string{"verdict"}, nil)
	contract, _ := readNodeEndingContract()

	result := endingTestCall(t, contract, durable, "verdict", map[string]any{"result": "maybe", "summary": "x"})
	if !endingTestIsError(result) {
		t.Fatalf("verdict with unknown result accepted: %v", result)
	}
	if _, err := os.Stat(filepath.Join(durable, "ending.json")); err == nil {
		t.Fatal("refused verdict wrote ending.json")
	}
}

func TestEndingVerdictAcceptsFailedAndBlocked(t *testing.T) {
	t.Chdir(t.TempDir())
	endingTestContract(t, "verdict", []string{"verdict"}, nil)
	contract, _ := readNodeEndingContract()
	for _, result := range []string{"failed", "blocked"} {
		durable := t.TempDir()
		got := endingTestCall(t, contract, durable, "verdict", map[string]any{
			"result": result, "summary": "s", "blockers": []any{"the gate is red"},
		})
		if endingTestIsError(got) {
			t.Fatalf("verdict %s refused: %v", result, got)
		}
		if endingTestRecord(t, durable)["result"] != result {
			t.Fatalf("ending record result != %s", result)
		}
	}
}

func TestEndingVerdictRefusesDoneWithBlockers(t *testing.T) {
	t.Chdir(t.TempDir())
	durable := t.TempDir()
	endingTestContract(t, "verdict", []string{"verdict"}, nil)
	contract, _ := readNodeEndingContract()

	result := endingTestCall(t, contract, durable, "verdict", map[string]any{
		"result": "done", "summary": "s", "blockers": []any{"still broken"},
	})
	if !endingTestIsError(result) {
		t.Fatalf("done with blockers accepted: %v", result)
	}
	if _, err := os.Stat(filepath.Join(durable, "ending.json")); err == nil {
		t.Fatal("refused verdict wrote ending.json")
	}
}

func TestEndingVerdictChecksRequiredArtifacts(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	durable := t.TempDir()
	endingTestContract(t, "verdict", []string{"verdict"}, []string{"report.md"})
	contract, _ := readNodeEndingContract()

	if result := endingTestCall(t, contract, durable, "verdict", map[string]any{"result": "done", "summary": "s"}); !endingTestIsError(result) {
		t.Fatalf("verdict accepted with missing artifact: %v", result)
	}
	if err := os.WriteFile(filepath.Join(cwd, "report.md"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if result := endingTestCall(t, contract, durable, "verdict", map[string]any{"result": "done", "summary": "s"}); !endingTestIsError(result) {
		t.Fatalf("verdict accepted with empty artifact: %v", result)
	}
	if err := os.WriteFile(filepath.Join(cwd, "report.md"), []byte("findings\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if result := endingTestCall(t, contract, durable, "verdict", map[string]any{"result": "done", "summary": "s"}); endingTestIsError(result) {
		t.Fatalf("verdict refused with written artifact: %v", result)
	}
}

func TestFinishNodeChecksRequiredArtifacts(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	durable := t.TempDir()
	endingTestContract(t, "plan", []string{"finish_node", "obstacle"}, []string{"plan.md"})
	contract, _ := readNodeEndingContract()

	if result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "planned"}); !endingTestIsError(result) {
		t.Fatalf("finish_node accepted with missing artifact: %v", result)
	}
	if _, err := os.Stat(filepath.Join(durable, "ending.json")); err == nil {
		t.Fatal("refused finish_node wrote ending.json")
	}
	if err := os.WriteFile(filepath.Join(cwd, "plan.md"), []byte("plan\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if result := endingTestCall(t, contract, durable, "finish_node", map[string]any{"summary": "planned"}); endingTestIsError(result) {
		t.Fatalf("finish_node refused with written artifact: %v", result)
	}
	if record := endingTestRecord(t, durable); record["kind"] != "plan" || record["summary"] != "planned" {
		t.Fatalf("ending record = %v", record)
	}
}

func TestEndingToolsAdvertisedByContractKind(t *testing.T) {
	names := func(tools []map[string]any) []string {
		var out []string
		for _, tool := range tools {
			out = append(out, tool["name"].(string))
		}
		return out
	}
	verdict := names(nodeEndingMCPTools(&nodeEndingContract{Kind: "verdict"}))
	if strings.Join(verdict, ",") != "verdict" {
		t.Fatalf("verdict tools = %v", verdict)
	}
	finish := names(nodeEndingMCPTools(&nodeEndingContract{Kind: "report"}))
	if strings.Join(finish, ",") != "finish_node" {
		t.Fatalf("finish tools = %v", finish)
	}
}

func stopHookInput(t *testing.T, durable string) string {
	t.Helper()
	t.Setenv("YOLO_DURABLE_DIR", durable)
	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader("{}")
	if code := RunLanding([]string{"ending-stop", "--durable", durable}, stdin, &stdout, &stderr); code != 0 {
		t.Fatalf("ending-stop exit %d: %s", code, stderr.String())
	}
	return stdout.String()
}

func TestStopHookBlocksSilentExitNamingRequiredTools(t *testing.T) {
	t.Chdir(t.TempDir())
	durable := t.TempDir()
	endingTestContract(t, "verdict", []string{"verdict", "obstacle"}, nil)

	out := stopHookInput(t, durable)
	var decision map[string]any
	if err := json.Unmarshal([]byte(out), &decision); err != nil {
		t.Fatalf("stop hook output %q: %v", out, err)
	}
	if decision["decision"] != "block" {
		t.Fatalf("decision = %v, want block", decision)
	}
	reason, _ := decision["reason"].(string)
	if !strings.Contains(reason, "`verdict`") || !strings.Contains(reason, "`obstacle`") {
		t.Fatalf("reason %q does not name the required tools", reason)
	}
	raw, err := os.ReadFile(filepath.Join(durable, "ending-nudges"))
	if err != nil || strings.TrimSpace(string(raw)) != "1" {
		t.Fatalf("nudge counter = %q, %v; want 1", raw, err)
	}
}

func TestStopHookAllowsExitAfterEndingTool(t *testing.T) {
	t.Chdir(t.TempDir())
	durable := t.TempDir()
	endingTestContract(t, "verdict", []string{"verdict"}, nil)
	contract, _ := readNodeEndingContract()
	if result := endingTestCall(t, contract, durable, "verdict", map[string]any{"result": "failed", "summary": "no"}); endingTestIsError(result) {
		t.Fatalf("verdict refused: %v", result)
	}

	if out := stopHookInput(t, durable); out != "" {
		t.Fatalf("stop hook blocked after an accepted verdict: %s", out)
	}
}

func TestStopHookTerminatesAfterMaxNudges(t *testing.T) {
	t.Chdir(t.TempDir())
	durable := t.TempDir()
	endingTestContract(t, "verdict", []string{"verdict"}, nil)

	for i := 1; i <= 2; i++ {
		if out := stopHookInput(t, durable); !strings.Contains(out, `"block"`) {
			t.Fatalf("nudge %d not blocked: %q", i, out)
		}
	}
	if out := stopHookInput(t, durable); out != "" {
		t.Fatalf("stop hook blocked past max_nudges: %s", out)
	}
}

func TestEndingPrepareWritesStopHookSettings(t *testing.T) {
	durable := t.TempDir()
	t.Setenv("TILLR_NODE_ENDING_CONTRACT", `{"kind":"verdict","required_tools":["verdict"],"max_nudges":2}`)
	settingsPath, err := prepareNodeEnding(durable)
	if err != nil {
		t.Fatalf("prepareNodeEnding: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"Stop"`) || !strings.Contains(string(raw), "ending-stop") {
		t.Fatalf("ending settings lack the Stop hook: %s", raw)
	}
	mcpRaw, err := os.ReadFile(filepath.Join(durable, "claude-ending-mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mcpRaw), "--ending") {
		t.Fatalf("ending MCP server lacks --ending: %s", mcpRaw)
	}
}

func TestEndingPrepareSkipsLandContract(t *testing.T) {
	durable := t.TempDir()
	t.Setenv("TILLR_NODE_ENDING_CONTRACT", `{"kind":"land","required_tools":["land"]}`)
	settingsPath, err := prepareNodeEnding(durable)
	if err != nil || settingsPath != "" {
		t.Fatalf("prepareNodeEnding for land = %q, %v; want no guard", settingsPath, err)
	}
}
