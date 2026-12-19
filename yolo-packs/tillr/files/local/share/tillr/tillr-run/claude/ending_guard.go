package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr-run/run"
)

// Node ending guard for Claude runs. It mirrors the Pi guard in
// backends/pi/ending-guard.ts for verdict and finish nodes: the contract comes from
// TILLR_NODE_ENDING_CONTRACT, an accepted ending call writes ending.json, and a Stop hook
// blocks a silent exit until a required tool has been accepted or max_nudges is spent.
// Land nodes keep their own guard in landing.go.

const (
	nodeEndingContractEnv   = "TILLR_NODE_ENDING_CONTRACT"
	nodeEndingNudgeFile     = "ending-nudges"
	nodeEndingMCPFile       = "claude-ending-mcp.json"
	nodeEndingSettingsFile  = "claude-ending-settings.json"
	defaultNodeEndingNudges = 2
	verdictTool             = "verdict"
	finishNodeTool          = "finish_node"
)

var verdictResults = []string{"done", "failed", "blocked"}

// nodeEndingContract is the typed ending a node must reach. MaxNudges is a pointer so an
// explicit 0 means no nudges while an absent value takes the default.
type nodeEndingContract struct {
	Kind              string   `json:"kind"`
	RequiredTools     []string `json:"required_tools"`
	RequiredArtifacts []string `json:"required_artifacts,omitempty"`
	MaxNudges         *int     `json:"max_nudges,omitempty"`
}

func (c *nodeEndingContract) maxNudges() int {
	if c.MaxNudges == nil {
		return defaultNodeEndingNudges
	}
	return *c.MaxNudges
}

// endingToolName is the ending tool this node's kind is served by.
func (c *nodeEndingContract) endingToolName() string {
	if c.Kind == "verdict" {
		return verdictTool
	}
	return finishNodeTool
}

// readNodeEndingContract returns the contract from the environment, or nil when no guard
// applies: no contract, or a land node.
func readNodeEndingContract() (*nodeEndingContract, error) {
	raw := os.Getenv(nodeEndingContractEnv)
	if raw == "" {
		return nil, nil
	}
	var contract nodeEndingContract
	if err := json.Unmarshal([]byte(raw), &contract); err != nil {
		return nil, fmt.Errorf("%s is malformed: %w", nodeEndingContractEnv, err)
	}
	if contract.Kind == "land" {
		return nil, nil
	}
	return &contract, nil
}

func nodeEndingMCPTools(contract *nodeEndingContract) []map[string]any {
	reportPath := map[string]any{"type": "string"}
	if contract.endingToolName() == verdictTool {
		return []map[string]any{{
			"name":        verdictTool,
			"description": "End this judge node with its verdict: done, failed, or blocked.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"result":      map[string]any{"type": "string", "enum": verdictResults},
					"summary":     map[string]any{"type": "string"},
					"blockers":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"report_path": reportPath,
				},
				"required":             []string{"result", "summary"},
				"additionalProperties": false,
			},
		}}
	}
	return []map[string]any{{
		"name":        finishNodeTool,
		"description": "End this node after its required artifacts are written.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"summary":     map[string]any{"type": "string"},
				"report_path": reportPath,
			},
			"required":             []string{"summary"},
			"additionalProperties": false,
		},
	}}
}

// callNodeEndingTool validates an ending call, writes ending.json on acceptance, and returns
// the MCP tool result. A refusal returns isError true and writes nothing.
func callNodeEndingTool(params map[string]any, durable string, contract *nodeEndingContract) map[string]any {
	name := strField(params, "name")
	arguments, _ := params["arguments"].(map[string]any)
	if name != contract.endingToolName() {
		return blockingToolError(fmt.Sprintf("this node ends with mcp__tillr__%s; %q is not its ending tool.", contract.endingToolName(), name))
	}
	if err := checkNodeEndingArtifacts(contract.RequiredArtifacts); err != nil {
		return blockingToolError(err.Error())
	}
	summary := strings.TrimSpace(strField(arguments, "summary"))
	if summary == "" {
		return blockingToolError("summary is required.")
	}
	if name == finishNodeTool {
		if refusal := conflictAnswerRefusalFor(contract, durable, summary, strField(arguments, "report_path")); refusal != "" {
			return blockingToolError(refusal)
		}
	}
	record := map[string]any{
		"tool":        name,
		"kind":        contract.Kind,
		"summary":     summary,
		"report_path": strField(arguments, "report_path"),
	}
	if name == finishNodeTool {
		if err := writeNodeEndingRecord(durable, record); err != nil {
			return blockingToolError(err.Error())
		}
		return map[string]any{
			"content": []any{map[string]any{"type": "text", "text": "Node finished: " + summary}},
		}
	}

	result := strField(arguments, "result")
	if !slices.Contains(verdictResults, result) {
		return blockingToolError("result must be one of: " + strings.Join(verdictResults, ", ") + ".")
	}
	blockers, err := stringListArg(arguments["blockers"])
	if err != nil {
		return blockingToolError(err.Error())
	}
	if result == "done" && len(blockers) > 0 {
		return blockingToolError("result done is refused while blockers are listed; use failed or blocked.")
	}
	record["result"] = result
	record["blockers"] = blockers
	if err := writeNodeEndingRecord(durable, record); err != nil {
		return blockingToolError(err.Error())
	}
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": "RESULT: " + result + "\n" + summary}},
	}
}

func stringListArg(raw any) ([]string, error) {
	if raw == nil {
		return []string{}, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("blockers must be an array of strings.")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, errors.New("blockers must be an array of strings.")
		}
		out = append(out, text)
	}
	return out, nil
}

// checkNodeEndingArtifacts requires each path, relative to the working directory, to exist
// and be non-empty.
func checkNodeEndingArtifacts(paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	for _, rel := range paths {
		info, err := os.Stat(filepath.Join(cwd, rel))
		if err != nil {
			return fmt.Errorf("required artifact %s is missing; write it before ending.", rel)
		}
		if info.Size() == 0 {
			return fmt.Errorf("required artifact %s is empty; write it before ending.", rel)
		}
	}
	return nil
}

func writeNodeEndingRecord(durable string, record map[string]any) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(durable, run.EndingRecordFile), append(encoded, '\n'), 0o644)
}

// nodeEndingAccepted reports whether ending.json records an accepted call to a required tool.
func nodeEndingAccepted(durable string, required []string) bool {
	record, err := readRecord(filepath.Join(durable, run.EndingRecordFile))
	if err != nil || record == nil {
		return false
	}
	return slices.Contains(required, strField(record, "tool"))
}

// nodeEndingStopReason is the Stop hook decision: a block reason while a required ending
// tool is unaccepted and nudges remain, or "" to let the session end.
func nodeEndingStopReason(durable string) (string, error) {
	contract, err := readNodeEndingContract()
	if err != nil || contract == nil {
		return "", err
	}
	if pause := os.Getenv("TILLR_PAUSE_REQUEST"); pause != "" {
		if _, err := os.Stat(pause); err == nil {
			return "", nil
		}
	}
	if nodeEndingAccepted(durable, contract.RequiredTools) {
		return "", nil
	}
	counterPath := filepath.Join(durable, nodeEndingNudgeFile)
	nudges := 0
	if raw, err := os.ReadFile(counterPath); err == nil {
		nudges, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			return "", fmt.Errorf("%s is malformed: %w", counterPath, err)
		}
	}
	if nudges >= contract.maxNudges() {
		return "", nil
	}
	if err := os.WriteFile(counterPath, []byte(strconv.Itoa(nudges+1)+"\n"), 0o644); err != nil {
		return "", err
	}
	names := make([]string, 0, len(contract.RequiredTools))
	for _, tool := range contract.RequiredTools {
		names = append(names, "`"+tool+"`")
	}
	return "You ended without calling a required ending tool. Call " + strings.Join(names, " or ") + ".", nil
}

// prepareNodeEnding writes the ending MCP server and the settings that carry the Stop hook
// into durable. It returns the settings path, or "" when no guard applies.
func prepareNodeEnding(durable string) (string, error) {
	contract, err := readNodeEndingContract()
	if err != nil || contract == nil {
		return "", err
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", err
	}
	mcp := map[string]any{
		"mcpServers": map[string]any{
			serverName: map[string]any{
				"type":    "stdio",
				"command": exe,
				"args":    []string{"claude-landing", "mcp", "--durable", durable, "--ending"},
			},
		},
	}
	stopCommand := strings.Join([]string{shQuote(exe), "claude-landing", "ending-stop", "--durable", shQuote(durable)}, " ")
	settings := map[string]any{
		"hooks": map[string]any{
			"Stop": []any{map[string]any{
				"hooks": []any{map[string]any{"type": "command", "command": stopCommand}},
			}},
		},
	}
	settingsPath := filepath.Join(durable, nodeEndingSettingsFile)
	for _, item := range []struct {
		path string
		body any
	}{
		{filepath.Join(durable, nodeEndingMCPFile), mcp},
		{settingsPath, settings},
	} {
		encoded, err := json.Marshal(item.body)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(item.path, append(encoded, '\n'), 0o644); err != nil {
			return "", err
		}
	}
	return settingsPath, nil
}
