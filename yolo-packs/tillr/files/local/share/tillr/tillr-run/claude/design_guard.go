package claude

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const parallelScoutSyntax = `Call the Agent tool in parallel with subagent_type: "scout" for each task`

// DesignParentToolLimits mirrors policy.ParentToolLimits in subagent-policy.json.
type DesignParentToolLimits struct {
	StrippedTools     []string `json:"stripped_tools"`
	UncappedCommands  []string `json:"uncapped_commands"`
	ShellWarnAt       int      `json:"shell_warn_at"`
	ShellCap          int      `json:"shell_cap"`
	ReadWarnAt        int      `json:"read_warn_at"`
	ReadCap           int      `json:"read_cap"`
	ReadBonusPerBatch int      `json:"read_bonus_per_batch"`
	ScoutUnlockOnFail bool     `json:"scout_unlock_on_fail"`
}

// DesignSubagentPolicy is the subset of subagent-policy.json read by claude-design-guard.
type DesignSubagentPolicy struct {
	Seat         string                  `json:"seat"`
	ParentLimits *DesignParentToolLimits `json:"parent_limits,omitempty"`
	Agents       map[string]struct {
		Fallbacks []any `json:"fallbacks,omitempty"`
	} `json:"agents"`
}

// DesignGuardState is the per-run mutable state persisted across Claude hook invocations.
type DesignGuardState struct {
	ReadCount             int  `json:"read_count"`
	ShellCount            int  `json:"shell_count"`
	CompletedScoutBatches int  `json:"completed_scout_batches"`
	ScoutFailures         int  `json:"scout_failures"`
	Unlocked              bool `json:"unlocked"`
	ScoutFallback         bool `json:"scout_fallback"`
}

func (s DesignGuardState) CurrentReadCap(limits DesignParentToolLimits) int {
	return limits.ReadCap + s.CompletedScoutBatches*limits.ReadBonusPerBatch
}

// SplitShellSegments splits a shell command on &&, ||, ;, |, and newlines outside quotes.
func SplitShellSegments(command string) []string {
	var segments []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	escaped := false
	for i := 0; i < len(command); i++ {
		ch := command[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && !inSingle {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
			cur.WriteByte(ch)
			continue
		}
		if ch == '"' && !inSingle {
			inDouble = !inDouble
			cur.WriteByte(ch)
			continue
		}
		if !inSingle && !inDouble {
			if (ch == '&' && i+1 < len(command) && command[i+1] == '&') ||
				(ch == '|' && i+1 < len(command) && command[i+1] == '|') {
				segments = append(segments, cur.String())
				cur.Reset()
				i++
				continue
			}
			if ch == ';' || ch == '|' || ch == '\n' {
				segments = append(segments, cur.String())
				cur.Reset()
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		segments = append(segments, cur.String())
	}
	return segments
}

// uncappedEnvNames are the environment assignments that may precede an uncapped command
// (`GOMAXPROCS=2 go test ...`). Any other leading assignment (PATH, GIT_SSH_COMMAND,
// GOFLAGS) can run a different program, so it keeps the command capped.
var uncappedEnvNames = map[string]bool{"GOMAXPROCS": true, "CGO_ENABLED": true, "CI": true}

// stripUncappedEnvPrefix removes leading allowed `NAME=value` assignments from one segment.
func stripUncappedEnvPrefix(part string) string {
	for {
		word, rest, found := strings.Cut(part, " ")
		name, _, isAssign := strings.Cut(word, "=")
		if !found || !isAssign || !uncappedEnvNames[name] {
			return part
		}
		part = strings.TrimLeft(rest, " ")
	}
}

// shellWords tokenizes the command-shaped prefix needed by git bookkeeping matching.
// SplitShellSegments already isolates operators, so this only needs to preserve whitespace
// inside quotes and remove shell quoting from global git option values.
func shellWords(part string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	escaped := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(part); i++ {
		ch := part[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			flush()
			continue
		}
		cur.WriteByte(ch)
	}
	if escaped {
		cur.WriteByte('\\')
	}
	flush()
	return out
}

var gitValueGlobalOptions = map[string]bool{
	"-C": true, "-c": true, "--git-dir": true, "--work-tree": true,
	"--namespace": true, "--super-prefix": true, "--config-env": true, "--exec-path": true,
}

var gitBooleanGlobalOptions = map[string]bool{
	"-p": true, "--paginate": true, "-P": true, "--no-pager": true,
	"--no-replace-objects": true, "--bare": true, "--literal-pathspecs": true,
	"--glob-pathspecs": true, "--noglob-pathspecs": true, "--icase-pathspecs": true,
	"--no-optional-locks": true, "--no-advice": true,
}

// isGitBookkeepingCommand applies the git bookkeeping floor independently of policy.
func isGitBookkeepingCommand(part string) bool {
	words := shellWords(part)
	if len(words) == 0 || words[0] != "git" {
		return false
	}
	for i := 1; i < len(words); {
		word := words[i]
		if word == "--" {
			i++
			if i >= len(words) {
				return false
			}
			switch words[i] {
			case "add", "commit", "status", "diff":
				return true
			default:
				return false
			}
		}
		if gitBooleanGlobalOptions[word] {
			i++
			continue
		}
		if gitValueGlobalOptions[word] {
			if i+1 >= len(words) {
				return false
			}
			i += 2
			continue
		}
		attached := false
		for option := range gitValueGlobalOptions {
			if strings.HasPrefix(word, option+"=") || (option == "-C" || option == "-c") && strings.HasPrefix(word, option) && len(word) > len(option) {
				attached = true
				break
			}
		}
		if attached {
			i++
			continue
		}
		switch word {
		case "add", "commit", "status", "diff":
			return true
		default:
			return false
		}
	}
	return false
}

// IsUncappedShellCommand reports whether every non-empty, non-cd segment in command
// starts with an allowed prefix or is built-in git bookkeeping.
func IsUncappedShellCommand(command string, uncappedPrefixes []string) bool {
	for _, raw := range SplitShellSegments(command) {
		part := stripUncappedEnvPrefix(strings.TrimSpace(raw))
		if part == "" || part == "cd" || strings.HasPrefix(part, "cd ") {
			continue
		}
		if isGitBookkeepingCommand(part) {
			continue
		}
		matched := false
		for _, prefix := range uncappedPrefixes {
			if part == prefix || strings.HasPrefix(part, prefix+" ") {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func readSubagentPolicy(path string) (DesignSubagentPolicy, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return DesignSubagentPolicy{}, err
	}
	var p DesignSubagentPolicy
	if err := json.Unmarshal(raw, &p); err != nil {
		return DesignSubagentPolicy{}, err
	}
	return p, nil
}

func readGuardState(path string) (DesignGuardState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DesignGuardState{}, nil
		}
		return DesignGuardState{}, err
	}
	var s DesignGuardState
	if err := json.Unmarshal(raw, &s); err != nil {
		return DesignGuardState{}, err
	}
	return s, nil
}

func writeGuardState(path string, s DesignGuardState) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

func isStrippedClaudeTool(toolName string, stripped []string) bool {
	lower := strings.ToLower(toolName)
	for _, t := range stripped {
		if strings.ToLower(t) == lower {
			return true
		}
	}
	// Claude's built-in search/list equivalents for grep/find/ls.
	if lower == "glob" || lower == "ls" || lower == "grep" {
		for _, t := range stripped {
			lt := strings.ToLower(t)
			if lt == "grep" || lt == "find" || lt == "ls" {
				return true
			}
		}
	}
	return false
}

func isClaudeScoutCall(toolName string, input map[string]any) bool {
	lower := strings.ToLower(toolName)
	if lower != "agent" && lower != "task" {
		return false
	}
	subType := strings.ToLower(strField(input, "subagent_type"))
	return subType == "" || subType == "scout"
}

func isClaudeScoutFailureOrEmpty(event map[string]any) bool {
	if b, ok := event["is_error"].(bool); ok && b {
		return true
	}
	resp := event["tool_response"]
	if resp == nil {
		return true
	}
	switch v := resp.(type) {
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return true
		}
		lower := strings.ToLower(trimmed)
		if strings.Contains(lower, "timed out") || strings.Contains(lower, "timeout") {
			return true
		}
	case map[string]any:
		if b, ok := v["is_error"].(bool); ok && b {
			return true
		}
		if b, ok := v["timed_out"].(bool); ok && b {
			return true
		}
		if txt, ok := v["content"].(string); ok && strings.TrimSpace(txt) == "" {
			return true
		}
		if len(v) == 0 {
			return true
		}
	case []any:
		if len(v) == 0 {
			return true
		}
	}
	return false
}

// RunDesignGuard is the CLI entry point for `tillr-run claude-design-guard`.
func RunDesignGuard(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "claude-design-guard: subcommand required (prepare, pre-tool-use, post-tool-use)")
		return 2
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "prepare":
		return runDesignGuardPrepare(rest, stdout, stderr)
	case "pre-tool-use":
		return runDesignGuardPreToolUse(rest, stdin, stdout, stderr)
	case "post-tool-use":
		return runDesignGuardPostToolUse(rest, stdin, stdout, stderr)
	default:
		fmt.Fprintf(stderr, "claude-design-guard: unknown subcommand %q\n", sub)
		return 2
	}
}

func runDesignGuardPrepare(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("claude-design-guard prepare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	policyPath := fs.String("policy", "", "path to subagent-policy.json")
	durableDir := fs.String("durable", "", "durable directory for guard state and settings")
	settingsPath := fs.String("settings", "", "optional existing claude-settings.json to merge hooks into")
	settingsJSON := fs.String("settings-json", "", "optional JSON settings to merge hooks into")
	extraSettingsFile := fs.String("extra-settings-file", "", "optional NUL-separated settings specs to merge")
	scoutFallbackPath := fs.String("scout-fallback", "", "optional scout-fallback marker path to clear")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *policyPath == "" || *durableDir == "" {
		fmt.Fprintln(stderr, "claude-design-guard prepare: --policy and --durable are required")
		return 2
	}
	pol, err := readSubagentPolicy(*policyPath)
	if err != nil {
		fmt.Fprintf(stderr, "claude-design-guard prepare: reading policy: %v\n", err)
		return 1
	}
	if pol.ParentLimits == nil {
		return 0
	}
	if err := os.MkdirAll(*durableDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "claude-design-guard prepare: mkdir: %v\n", err)
		return 1
	}
	statePath := filepath.Join(*durableDir, "design-guard-state.json")
	if err := writeGuardState(statePath, DesignGuardState{}); err != nil {
		fmt.Fprintf(stderr, "claude-design-guard prepare: reset state: %v\n", err)
		return 1
	}
	if *scoutFallbackPath != "" {
		_ = os.Remove(*scoutFallbackPath)
	}
	_ = os.Remove(filepath.Join(*durableDir, "scout-fallback"))

	targetSettings := *settingsPath
	if targetSettings == "" {
		targetSettings = filepath.Join(*durableDir, "claude-guard-settings.json")
	}
	settings := map[string]any{}
	mergeSpec := func(spec string) error {
		if strings.TrimSpace(spec) == "" {
			return nil
		}
		incoming, err := loadSettingsSpec(spec)
		if err != nil {
			return err
		}
		mergeSettings(settings, incoming)
		return nil
	}
	if err := mergeSpec(*settingsJSON); err != nil {
		fmt.Fprintf(stderr, "claude-design-guard prepare: reading --settings-json: %v\n", err)
		return 1
	}
	if *extraSettingsFile != "" {
		raw, err := os.ReadFile(*extraSettingsFile)
		if err != nil {
			fmt.Fprintf(stderr, "claude-design-guard prepare: reading extra settings: %v\n", err)
			return 1
		}
		for _, spec := range strings.Split(string(raw), "\x00") {
			if strings.TrimSpace(spec) == "" {
				continue
			}
			if err := mergeSpec(spec); err != nil {
				fmt.Fprintf(stderr, "claude-design-guard prepare: reading extra settings: %v\n", err)
				return 1
			}
		}
	}
	if *settingsPath != "" {
		if raw, err := os.ReadFile(targetSettings); err == nil {
			var existing map[string]any
			if err := json.Unmarshal(raw, &existing); err == nil {
				mergeSettings(settings, existing)
			}
		}
	}
	hooks, ok := settings["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		settings["hooks"] = hooks
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "tillr-run"
	}
	launch := func(subcmd string) string {
		parts := []string{
			shQuote(exe), "claude-design-guard", subcmd,
			"--policy", shQuote(*policyPath),
			"--state", shQuote(statePath),
		}
		if *scoutFallbackPath != "" {
			parts = append(parts, "--scout-fallback", shQuote(*scoutFallbackPath))
		}
		return strings.Join(parts, " ")
	}
	preList, _ := hooks["PreToolUse"].([]any)
	hooks["PreToolUse"] = append(preList, map[string]any{
		"matcher": "*",
		"hooks": []any{
			map[string]any{"type": "command", "command": launch("pre-tool-use")},
		},
	})
	postList, _ := hooks["PostToolUse"].([]any)
	hooks["PostToolUse"] = append(postList, map[string]any{
		"matcher": "*",
		"hooks": []any{
			map[string]any{"type": "command", "command": launch("post-tool-use")},
		},
	})
	encoded, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "claude-design-guard prepare: %v\n", err)
		return 1
	}
	if err := os.WriteFile(targetSettings, append(encoded, '\n'), 0o644); err != nil {
		fmt.Fprintf(stderr, "claude-design-guard prepare: write settings: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, targetSettings)
	return 0
}

func runDesignGuardPreToolUse(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("claude-design-guard pre-tool-use", flag.ContinueOnError)
	fs.SetOutput(stderr)
	policyPath := fs.String("policy", "", "path to subagent-policy.json")
	statePath := fs.String("state", "", "path to design-guard-state.json")
	_ = fs.String("scout-fallback", "", "optional scout-fallback marker path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *policyPath == "" || *statePath == "" {
		return 0
	}
	pol, err := readSubagentPolicy(*policyPath)
	if err != nil || pol.ParentLimits == nil {
		return 0
	}
	raw, err := io.ReadAll(stdin)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return 0
	}
	var event map[string]any
	if err := json.Unmarshal(raw, &event); err != nil {
		return 0
	}
	// Subagent tool calls carry parent_tool_use_id; never cap a scout's own reads/searches.
	if strField(event, "parent_tool_use_id") != "" {
		return 0
	}
	state, err := readGuardState(*statePath)
	if err != nil || state.Unlocked {
		return 0
	}
	toolName := strField(event, "tool_name")
	toolInput, _ := event["tool_input"].(map[string]any)
	limits := *pol.ParentLimits

	var denyReason string
	if isStrippedClaudeTool(toolName, limits.StrippedTools) {
		denyReason = fmt.Sprintf("Tool %q is disabled on design-seat runs. Use parallel Tier-1 scouts instead: %s.", toolName, parallelScoutSyntax)
	} else if strings.EqualFold(toolName, "Bash") {
		cmd := strField(toolInput, "command")
		if !IsUncappedShellCommand(cmd, limits.UncappedCommands) && state.ShellCount >= limits.ShellCap {
			denyReason = fmt.Sprintf("Non-check shell call cap (%d) reached. Delegate broad searches or test runs to parallel Tier-1 scouts: %s.", limits.ShellCap, parallelScoutSyntax)
		}
	} else if strings.EqualFold(toolName, "Read") {
		cap := state.CurrentReadCap(limits)
		if state.ReadCount >= cap {
			denyReason = fmt.Sprintf("Direct read call cap (%d) reached (%d base + %d per completed scout batch). Delegate broad file surveys to parallel Tier-1 scouts: %s.", cap, limits.ReadCap, limits.ReadBonusPerBatch, parallelScoutSyntax)
		}
	}

	if denyReason == "" {
		return 0
	}
	out := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": denyReason,
		},
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return 1
	}
	fmt.Fprintln(stdout, string(encoded))
	return 0
}

func runDesignGuardPostToolUse(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("claude-design-guard post-tool-use", flag.ContinueOnError)
	fs.SetOutput(stderr)
	policyPath := fs.String("policy", "", "path to subagent-policy.json")
	statePath := fs.String("state", "", "path to design-guard-state.json")
	scoutFallbackPath := fs.String("scout-fallback", "", "optional scout-fallback marker path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *policyPath == "" || *statePath == "" {
		return 0
	}
	pol, err := readSubagentPolicy(*policyPath)
	if err != nil || pol.ParentLimits == nil {
		return 0
	}
	raw, err := io.ReadAll(stdin)
	if err != nil || len(strings.TrimSpace(string(raw))) == 0 {
		return 0
	}
	var event map[string]any
	if err := json.Unmarshal(raw, &event); err != nil {
		return 0
	}
	if strField(event, "parent_tool_use_id") != "" {
		return 0
	}
	state, err := readGuardState(*statePath)
	if err != nil {
		return 0
	}
	toolName := strField(event, "tool_name")
	toolInput, _ := event["tool_input"].(map[string]any)
	limits := *pol.ParentLimits

	var note string
	changed := false
	if strings.EqualFold(toolName, "Bash") {
		cmd := strField(toolInput, "command")
		if !IsUncappedShellCommand(cmd, limits.UncappedCommands) {
			state.ShellCount++
			changed = true
			if !state.Unlocked && state.ShellCount == limits.ShellWarnAt {
				note = fmt.Sprintf("[design-guard] Warning: %d/%d non-check shell calls used. Delegate broad searches or test runs to parallel Tier-1 scouts: %s.", state.ShellCount, limits.ShellCap, parallelScoutSyntax)
			}
		}
	} else if strings.EqualFold(toolName, "Read") {
		state.ReadCount++
		changed = true
		cap := state.CurrentReadCap(limits)
		if !state.Unlocked && state.ReadCount == limits.ReadWarnAt {
			note = fmt.Sprintf("[design-guard] Warning: %d/%d direct read calls used. Delegate broad file surveys to parallel Tier-1 scouts: %s.", state.ReadCount, cap, parallelScoutSyntax)
		}
	} else if isClaudeScoutCall(toolName, toolInput) {
		changed = true
		if isClaudeScoutFailureOrEmpty(event) {
			state.ScoutFailures++
			needed := 1
			if len(pol.Agents["scout"].Fallbacks) > 0 {
				needed = 2
			}
			if limits.ScoutUnlockOnFail && !state.Unlocked && state.ScoutFailures >= needed {
				state.Unlocked = true
				state.ScoutFallback = true
				if *scoutFallbackPath != "" {
					_ = os.WriteFile(*scoutFallbackPath, []byte("1\n"), 0o644)
				}
				_ = os.WriteFile(filepath.Join(filepath.Dir(*statePath), "scout-fallback"), []byte("1\n"), 0o644)
				note = "[design-guard] Scout failed or timed out after fallback retry; parent read and bash limits are now unlocked for the remainder of this run (scout_fallback: true)."
			} else if limits.ScoutUnlockOnFail && !state.Unlocked {
				note = "[design-guard] Scout call failed. Retry once on the scout seat's fallback chain; if the retry also fails, parent read and bash limits will unlock automatically."
			}
		} else {
			state.ScoutFailures = 0
			state.CompletedScoutBatches++
		}
	}

	if changed {
		if err := writeGuardState(*statePath, state); err != nil {
			fmt.Fprintf(stderr, "claude-design-guard post-tool-use: write state: %v\n", err)
		}
	}
	if note == "" {
		return 0
	}
	out := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "PostToolUse",
			"additionalContext": note,
		},
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return 1
	}
	fmt.Fprintln(stdout, string(encoded))
	return 0
}
