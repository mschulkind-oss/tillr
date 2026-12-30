package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-run/claude"
	"github.com/mschulkind-oss/tillr-run/run"
)

const (
	toolLand        = "land"
	toolObstacle    = "obstacle"
	toolNoChange    = "no_change"
	toolSurfaceWork = "surface_work"
	toolRebaseTrunk = "rebase_trunk"

	landingOfferFile  = "landing-offer.json"
	landingAnswerFile = "landing-answer.json"
)

type endingConfig struct {
	Capability          string
	HasEndingContract   bool
	WorkDir             string
	DurableDir          string
	BaseSHA             string
	BriefPath           string
	ReadOnly            bool
	NonLanding          bool
	AllowNoChange       bool
	AllowUnchangedPiece bool
	AllowReplyOnly      bool
	ArtifactsDir        string
}

func resolveEndingConfig(cfg Config) endingConfig {
	capStr := strings.TrimSpace(cfg.EndingCapability)
	if capStr == "" && cfg.ArtifactDir != "" {
		if raw, err := os.ReadFile(filepath.Join(cfg.ArtifactDir, "ending-capability")); err == nil {
			capStr = strings.TrimSpace(string(raw))
		}
	}
	hasCap := capStr != ""
	if capStr == "" {
		capStr = run.EndingFooter
	}

	baseSHA := strings.TrimSpace(cfg.BaseSHA)
	if baseSHA == "" && cfg.ArtifactDir != "" {
		if raw, err := os.ReadFile(filepath.Join(cfg.ArtifactDir, "base_sha")); err == nil {
			baseSHA = strings.TrimSpace(string(raw))
		}
	}

	allowNoChange := claude.AllowsNoChange(cfg.BriefPath)
	if cfg.AllowNoChange != nil {
		allowNoChange = *cfg.AllowNoChange
	}
	allowUnchanged := claude.AllowsUnchangedPiece(cfg.BriefPath)
	if cfg.AllowUnchangedPiece != nil {
		allowUnchanged = *cfg.AllowUnchangedPiece
	}

	artifactsDir := strings.TrimSpace(cfg.ArtifactsDir)
	if artifactsDir == "" && cfg.ArtifactDir != "" {
		artifactsDir = filepath.Join(cfg.ArtifactDir, "artifacts")
	}

	return endingConfig{
		Capability:          capStr,
		HasEndingContract:   hasCap || baseSHA != "",
		WorkDir:             strings.TrimSpace(cfg.WorkDir),
		DurableDir:          strings.TrimSpace(cfg.DurableDir),
		BaseSHA:             baseSHA,
		BriefPath:           strings.TrimSpace(cfg.BriefPath),
		ReadOnly:            cfg.ReadOnly,
		NonLanding:          cfg.NonLanding,
		AllowNoChange:       allowNoChange,
		AllowUnchangedPiece: allowUnchanged,
		AllowReplyOnly:      claude.AllowsReplyOnly(cfg.BriefPath),
		ArtifactsDir:        artifactsDir,
	}
}

// CallSuspends reports whether this run uses suspending ending tools.
func (ec endingConfig) CallSuspends() bool {
	return ec.Capability == run.EndingCallSuspends && !ec.NonLanding && ec.BaseSHA != "" && ec.DurableDir != ""
}

func isEndingTool(name string) bool {
	return name == toolLand || name == toolObstacle || name == toolNoChange || name == toolSurfaceWork
}

func endingToolDefinitions(ec endingConfig) []ToolDef {
	if !ec.HasEndingContract {
		return nil
	}
	var defs []ToolDef
	if ec.CallSuspends() && !ec.ReadOnly {
		defs = append(defs, ToolDef{
			Name:        toolLand,
			Description: "Offer the commit at HEAD for landing. Required JSON must validate before parking. In left_undone, copy a saved request quote or use an effective filer criterion ID; never use a standard criterion.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"left_undone":{"type":"array","description":"Optional list of sentences or criteria left undone due to a request flaw, with reason and evidence.","items":{"type":"object","properties":{"quote":{"type":"string"},"criterion_id":{"type":"string"},"reason":{"type":"string","enum":["other-seat","tree-does-not-establish","tree-contradicts","ruling-forbids"]},"evidence":{"type":"string"}},"required":["reason","evidence"],"additionalProperties":false}},"outside_work":{"type":"array","description":"Optional list of outside-work defects discovered while working (surface-and-continue).","items":{"type":"object","properties":{"title":{"type":"string"},"words":{"type":"string"},"cause_key":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"criteria":{"type":"array","items":{"type":"string"}},"seat":{"type":"string","enum":["build","design"]}},"required":["title","words"],"additionalProperties":false}},"flake_claims":{"type":"array","description":"Optional list of failing tests judged unrelated to this change, with evidence for flake quarantine.","items":{"type":"object","properties":{"selector":{"type":"string"},"evidence":{"type":"string"},"output":{"type":"string"}},"required":["selector","evidence"],"additionalProperties":false}},"working_methods":{"type":"array","description":"Optional list of up to 3 reusable working methods discovered during this run (repository terms only; no item or run IDs).","items":{"type":"object","properties":{"method_key":{"type":"string"},"summary":{"type":"string"},"commands":{"type":"array","items":{"type":"string"}},"paths":{"type":"array","items":{"type":"string"}},"symptom":{"type":"string"},"recipe":{"type":"string"},"retire_when":{"type":"string"}},"required":["method_key","summary","commands","recipe","retire_when"],"additionalProperties":false}}},"additionalProperties":false}`),
		})
		defs = append(defs, ToolDef{
			Name:        toolRebaseTrunk,
			Description: "Rebase the lane worktree onto the authorized target commit in <lane>/trunk-green.json or <lane>/trunk-overlap.json and advance the recorded base via tillr-run lane-rebase.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"reconcile":{"type":"boolean","description":"Advance base to target_sha and materialize conflict markers onto target_sha if the rebase conflicts."}},"additionalProperties":false}`),
		})
	}
	defs = append(defs, ToolDef{
		Name:        toolObstacle,
		Description: "Report an obstacle that prevents finishing this run. Provide kind and that kind's required fields.",
		InputSchema: json.RawMessage(`{"type":"object","required":["kind"],"properties":{"kind":{"type":"string","enum":["access","definition","owner","seat","tooling","trunk"]},"criteria":{"type":"string"},"evidence":{"type":"string"},"decisions":{"type":"string","description":"For a definition obstacle, optionally list the settled decision IDs the request breaks: <id>, ... or <path>#<id>."},"paths":{"type":"string","description":"For a tooling obstacle, name the tool's repository-relative paths."},"checks":{"type":"string"},"base":{"type":"string"},"command":{"type":"string"},"tried":{"type":"string"},"missing":{"type":"string"},"question":{"type":"string"}},"additionalProperties":false}`),
	})
	if ec.CallSuspends() {
		defs = append(defs, ToolDef{
			Name:        toolSurfaceWork,
			Description: "Surface broken work outside this item mid-run: mode \"continue\" files/attaches and resumes in-turn; mode \"block\" preserves progress and parks on the prerequisite.",
			InputSchema: json.RawMessage(`{"type":"object","required":["mode","title","words"],"properties":{"mode":{"type":"string","enum":["continue","block"]},"block_reason":{"type":"string"},"title":{"type":"string"},"words":{"type":"string"},"cause_key":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"criteria":{"type":"array","items":{"type":"string"}},"seat":{"type":"string","enum":["build","design"]}},"additionalProperties":false}`),
		})
	}
	if ec.AllowNoChange {
		defs = append(defs, ToolDef{
			Name:        toolNoChange,
			Description: "Report a reproduced finding that nothing in the repository needs changing.",
			InputSchema: json.RawMessage(`{"type":"object","required":["cause","evidence","why_no_change"],"properties":{"cause":{"type":"string"},"evidence":{"type":"string"},"why_no_change":{"type":"string"},"outside_work":{"type":"array","description":"Optional list of outside-work defects discovered while working (surface-and-continue).","items":{"type":"object","properties":{"title":{"type":"string"},"words":{"type":"string"},"cause_key":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"criteria":{"type":"array","items":{"type":"string"}},"seat":{"type":"string","enum":["build","design"]}},"required":["title","words"],"additionalProperties":false}},"working_methods":{"type":"array","description":"Optional list of up to 3 reusable working methods discovered during this run (repository terms only; no item or run IDs).","items":{"type":"object","properties":{"method_key":{"type":"string"},"summary":{"type":"string"},"commands":{"type":"array","items":{"type":"string"}},"paths":{"type":"array","items":{"type":"string"}},"symptom":{"type":"string"},"recipe":{"type":"string"},"retire_when":{"type":"string"}},"required":["method_key","summary","commands","recipe","retire_when"],"additionalProperties":false}}},"additionalProperties":false}`),
		})
	}
	return defs
}

func mergeEndingToolDefinitions(base []ToolDef, ec endingConfig) []ToolDef {
	seen := make(map[string]struct{}, len(base))
	out := make([]ToolDef, 0, len(base)+3)
	for _, d := range base {
		seen[d.Name] = struct{}{}
		out = append(out, d)
	}
	for _, d := range endingToolDefinitions(ec) {
		if _, exists := seen[d.Name]; !exists {
			out = append(out, d)
		}
	}
	return out
}

func decodeToolInputMap(raw json.RawMessage) (map[string]any, error) {
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	if err := run.ValidateEndingJSON(raw); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func executeRebaseTrunkTool(ctx context.Context, ec endingConfig, call ContentBlock) (string, bool) {
	input, err := decodeToolInputMap(call.Input)
	if err != nil {
		return err.Error(), true
	}
	bin := strings.TrimSpace(os.Getenv("TILLR_RUN_BIN"))
	if bin == "" {
		if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
			bin = exe
		} else {
			bin = "tillr-run"
		}
	}
	cmdArgs := []string{"lane-rebase", "--json", "--worktree", ec.WorkDir, "--durable-dir", ec.DurableDir}
	if strings.TrimSpace(ec.BaseSHA) != "" {
		cmdArgs = append(cmdArgs, "--base", ec.BaseSHA)
	}
	if laneDir := run.ResolveLaneDir(ec.DurableDir, ec.WorkDir); laneDir != "" {
		cmdArgs = append(cmdArgs, "--lane-dir", laneDir)
	}
	if reconcile, _ := input["reconcile"].(bool); reconcile {
		cmdArgs = append(cmdArgs, "--reconcile")
	}
	cmd := exec.CommandContext(ctx, bin, cmdArgs...)
	cmd.Dir = ec.WorkDir
	var stdoutBuf, stderrBuf strings.Builder
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	runErr := cmd.Run()
	outText := strings.TrimSpace(stdoutBuf.String())
	errText := strings.TrimSpace(stderrBuf.String())
	text := outText
	if outText != "" {
		var parsed map[string]any
		if json.Unmarshal([]byte(outText), &parsed) == nil {
			if msg, ok := parsed["message"].(string); ok && strings.TrimSpace(msg) != "" {
				text = strings.TrimSpace(msg)
			}
		}
	}
	if text == "" {
		text = errText
	}
	if text == "" && runErr != nil {
		text = runErr.Error()
	}
	if text == "" {
		text = "Rebased onto trunk target."
	}
	return text, runErr != nil
}

// executeEndingTool validates and executes land, obstacle, or no_change.
// When parked is true, the caller must leave the tool_use unanswered in the
// session transcript, emit {"type":"parked","toolCallId":call.ID}, and exit 0.
func executeEndingTool(ec endingConfig, sess *Session, call ContentBlock, batched bool) (resText string, isErr bool, parked bool) {
	input, err := decodeToolInputMap(call.Input)
	if err != nil {
		return fmt.Sprintf("%s: %v", call.Name, err), true, false
	}

	if call.Name == toolLand || call.Name == toolNoChange {
		if err := validateEndingOutputs(ec, true); err != nil {
			return err.Error(), true, false
		}
	}
	if call.Name == toolLand {
		if err := validateEndingCriterionIDs(ec, input["left_undone"]); err != nil {
			return err.Error(), true, false
		}
	}
	if !ec.CallSuspends() {
		text, footerErr := executeFooterEndingTool(ec, call.Name, input)
		return text, footerErr, false
	}

	if call.Name == toolLand && ec.ReadOnly {
		return "land is not available on a read-only stage.", true, false
	}
	if call.Name == toolNoChange && !ec.AllowNoChange {
		return "no_change is not allowed on this stage.", true, false
	}
	if batched {
		return fmt.Sprintf("Call `%s` by itself, never in a batch with another tool.", call.Name), true, false
	}

	cwd := ec.WorkDir
	if cwd == "" {
		var wdErr error
		cwd, wdErr = os.Getwd()
		if wdErr != nil {
			return fmt.Sprintf("%s: %v", call.Name, wdErr), true, false
		}
	}

	answer, err := claude.ReadJSONRecord(filepath.Join(ec.DurableDir, landingAnswerFile))
	if err != nil {
		return fmt.Sprintf("%s: reading landing answer: %v", call.Name, err), true, false
	}
	if answer != nil {
		if ansID, _ := answer["call_id"].(string); ansID == call.ID {
			text, _ := answer["text"].(string)
			if strings.TrimSpace(text) == "" {
				return fmt.Sprintf("%s: the staged landing answer has no text", call.Name), true, false
			}
			_ = os.Remove(filepath.Join(ec.DurableDir, landingAnswerFile))
			kind, _ := answer["kind"].(string)
			return text, kind != "surfaced", false
		}
	}

	offerPath := filepath.Join(ec.DurableDir, landingOfferFile)
	offer, err := claude.ReadJSONRecord(offerPath)
	if err != nil {
		return fmt.Sprintf("%s: reading landing offer: %v", call.Name, err), true, false
	}
	if offer != nil {
		offeredID, _ := offer["call_id"].(string)
		if offeredID == call.ID {
			return "", false, true
		}
		if sess != nil && sess.HasToolResult(offeredID) {
			_ = os.Remove(offerPath)
		} else {
			return fmt.Sprintf("Another ending call is open: %s. Make no other tool call; this session is ending.", offeredID), true, false
		}
	}

	transcript := ""
	if sess != nil {
		transcript = sess.Path
	}

	record, err := claude.BuildEndingOffer(claude.EndingOfferRequest{
		Tool:          call.Name,
		LandLabel:     toolLand,
		CallID:        call.ID,
		CWD:           cwd,
		Transcript:    transcript,
		DurableDir:    ec.DurableDir,
		BaseSHA:       ec.BaseSHA,
		BriefPath:     ec.BriefPath,
		AllowNoChange: ec.AllowNoChange,
		Input:         input,
		Answered: func(id string) bool {
			return sess != nil && sess.HasToolResult(id)
		},
		Answer: answer,
	})
	if err != nil {
		var ref *claude.RefusalError
		if errors.As(err, &ref) {
			return ref.Error(), true, false
		}
		return fmt.Sprintf("%s: %v", call.Name, err), true, false
	}

	if record != nil {
		if err := claude.WriteLandingOffer(offerPath, record); err != nil {
			return fmt.Sprintf("%s: writing landing offer: %v", call.Name, err), true, false
		}
		if err := claude.RecordOpenLandingState(ec.DurableDir, record); err != nil {
			return fmt.Sprintf("%s: updating landing state: %v", call.Name, err), true, false
		}
	}
	return "", false, true
}

func readEndingValidation(ec endingConfig) (run.EndingValidation, error) {
	var contract run.EndingValidation
	if ec.DurableDir == "" {
		return contract, nil
	}
	raw, err := os.ReadFile(filepath.Join(ec.DurableDir, run.EndingValidationFile))
	if os.IsNotExist(err) {
		return contract, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &contract)
	}
	return contract, err
}

func validateEndingCriterionIDs(ec endingConfig, raw any) error {
	contract, err := readEndingValidation(ec)
	if err != nil {
		return err
	}
	if raw == nil {
		return nil
	}
	entries, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("left_undone must be an array")
	}
	for i, entry := range entries {
		fields, ok := entry.(map[string]any)
		if !ok {
			return fmt.Errorf("left_undone[%d] must be an object", i)
		}
		for name, value := range fields {
			if !slices.Contains([]string{"quote", "criterion_id", "reason", "evidence"}, name) {
				return fmt.Errorf("left_undone[%d] has unknown field %q", i, name)
			}
			if _, ok := value.(string); !ok {
				return fmt.Errorf("left_undone[%d].%s must be a string", i, name)
			}
		}
		id, _ := fields["criterion_id"].(string)
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if slices.Contains([]string{"c1", "c2", "c3", "c4"}, id) || (contract.LeftUndoneCriterionIDs != nil && !slices.Contains(contract.LeftUndoneCriterionIDs, id)) {
			return fmt.Errorf("left_undone[%d].criterion_id %q is not an effective filer criterion; use a saved request quote alone when none applies", i, id)
		}
	}
	return nil
}

func validateEndingOutputs(ec endingConfig, required bool) error {
	contract, err := readEndingValidation(ec)
	if err != nil {
		return err
	}
	if required {
		for _, name := range contract.JSONOutputs {
			if err := validateEndingJSONFile(filepath.Join(ec.ArtifactsDir, name), true); err != nil {
				return err
			}
		}
	}
	for _, name := range contract.OptionalDurableJSON {
		if err := validateEndingJSONFile(filepath.Join(ec.DurableDir, name), false); err != nil {
			return err
		}
	}
	return nil
}

func validateEndingJSONFile(path string, required bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) && !required {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("write the required JSON output to %s before ending", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := run.ValidateEndingJSON(raw); err != nil {
		return fmt.Errorf("correct the invalid JSON in %s before ending: %w", path, err)
	}
	return nil
}

func executeFooterEndingTool(ec endingConfig, name string, input map[string]any) (string, bool) {
	switch name {
	case toolLand:
		return "`land` is not available in footer mode; commit your work and end your final message with `RESULT: done`.", true
	case toolObstacle:
		parsed, err := claude.ValidateObstacle(input)
		if err != nil {
			return err.Error(), true
		}
		kind, _ := parsed["kind"].(string)
		if kind == "seat" && ec.WorkDir != "" && ec.BaseSHA != "" {
			head, herr := claude.HeadOf(ec.WorkDir)
			dirty, derr := claude.DirtyPaths(ec.WorkDir)
			if herr == nil && derr == nil && head == ec.BaseSHA && len(dirty) == 0 {
				return "A seat obstacle needs an attempt: make a change or commit first, then report what you tried.", true
			}
		}
		fields, _ := parsed["fields"].(map[string]string)
		var b strings.Builder
		fmt.Fprintf(&b, "OBSTACLE: %s\n", kind)
		names := append(append([]string(nil), claude.ObstacleRequired[kind]...), claude.ObstacleOptional[kind]...)
		for _, reqField := range names {
			val := fields[reqField]
			if val == "" && !slices.Contains(claude.ObstacleRequired[kind], reqField) {
				continue
			}
			if strings.Contains(val, "\n") {
				fmt.Fprintf(&b, "%s:\n%s\n", reqField, val)
			} else {
				fmt.Fprintf(&b, "%s: %s\n", reqField, val)
			}
		}
		b.WriteString("RESULT: blocked")
		return b.String(), false
	case toolNoChange:
		if !ec.AllowNoChange {
			return "no_change is not allowed on this stage.", true
		}
		parsed, err := claude.ValidateNoChange(input)
		if err != nil {
			return err.Error(), true
		}
		if ec.WorkDir != "" && ec.BaseSHA != "" {
			if head, err := claude.HeadOf(ec.WorkDir); err == nil && head != ec.BaseSHA {
				return "A commit exists at HEAD (HEAD is not the staged base); end with `RESULT: done` instead.", true
			}
			if dirty, err := claude.DirtyPaths(ec.WorkDir); err == nil && len(dirty) > 0 {
				return "The worktree is not clean; commit or remove uncommitted paths before ending with no_change:\n" + strings.Join(dirty, "\n"), true
			}
		}
		return fmt.Sprintf("CAUSE: %s\nEVIDENCE: %s\nWHY_NO_CHANGE: %s\nRESULT: no_change",
			parsed["cause"], parsed["evidence"], parsed["why_no_change"]), false
	case toolSurfaceWork:
		return "`surface_work` is not available in footer mode; end with `SURFACE-BLOCK:` before `RESULT: blocked`, or `OUTSIDE-WORK:` before `RESULT: done`.", true
	default:
		return fmt.Sprintf("unknown ending tool %q", name), true
	}
}

// replayLandingAnswer checks whether landing-answer.json exists in durableDir
// and matches an unanswered trailing tool_use in sess. When it does, it appends
// the refusal as an is_error: true tool_result (plus any distinct resume prompt
// text in the same user message), removes landing-answer.json, and returns true.
func replayLandingAnswer(sess *Session, durableDir, resumePromptPath string) (bool, error) {
	if sess == nil || durableDir == "" || len(sess.Messages) == 0 {
		return false, nil
	}
	answerPath := filepath.Join(durableDir, landingAnswerFile)
	answer, err := claude.ReadJSONRecord(answerPath)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", answerPath, err)
	}
	if answer == nil {
		return false, nil
	}
	callID, _ := answer["call_id"].(string)
	answerText, _ := answer["text"].(string)
	if strings.TrimSpace(callID) == "" || strings.TrimSpace(answerText) == "" {
		return false, nil
	}

	last := sess.Messages[len(sess.Messages)-1]
	if last.Role != RoleAssistant {
		return false, nil
	}
	matched := false
	for _, blk := range last.Content {
		if blk.Type == BlockToolUse && blk.ID == callID {
			matched = true
			break
		}
	}
	if !matched {
		return false, nil
	}

	answerKind, _ := answer["kind"].(string)
	blocks := make([]ContentBlock, 0, len(last.Content)+1)
	for _, blk := range last.Content {
		if blk.Type != BlockToolUse || blk.ID == "" {
			continue
		}
		if blk.ID == callID {
			blocks = append(blocks, ContentBlock{
				Type:      BlockToolResult,
				ToolUseID: blk.ID,
				Content:   answerText,
				IsError:   answerKind != "surfaced",
			})
		} else {
			blocks = append(blocks, ContentBlock{
				Type:      BlockToolResult,
				ToolUseID: blk.ID,
				Content:   interruptedToolResultText,
				IsError:   true,
			})
		}
	}

	if resumePromptPath != "" {
		raw, err := os.ReadFile(resumePromptPath)
		if err != nil {
			return false, fmt.Errorf("reading resume prompt %s: %w", resumePromptPath, err)
		}
		promptText := strings.TrimSpace(string(raw))
		if promptText != "" && promptText != strings.TrimSpace(answerText) {
			blocks = append(blocks, ContentBlock{
				Type: BlockText,
				Text: string(raw),
			})
		}
	}

	if err := sess.AppendMessage(Message{
		Role:    RoleUser,
		Content: blocks,
	}); err != nil {
		return false, err
	}
	if err := os.Remove(answerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("removing %s: %w", answerPath, err)
	}
	return true, nil
}
