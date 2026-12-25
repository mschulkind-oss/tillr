package workflow

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// shellBinaries are refused as an exec check's binary. An exec check runs its argv
// directly, so a shell would hide a command line the workflow does not show.
var shellBinaries = map[string]bool{
	"sh": true, "bash": true, "dash": true, "zsh": true,
	"fish": true, "ksh": true, "csh": true, "tcsh": true,
}

// validateCheckSpec refuses a [steps.check] whose mode is neither exec nor agent,
// that asks for write access, or whose exec argv is empty, runs a shell, or names
// an absolute or parent-escaping binary path.
func validateCheckSpec(s Stage, source string) error {
	spec := s.Check
	switch spec.Mode {
	case "agent":
	case "exec":
		if len(spec.Argv) == 0 || spec.Argv[0] == "" {
			return fmt.Errorf("workflow-check-argv: %s: step %q exec check needs a non-empty argv", source, s.ID)
		}
		bin := spec.Argv[0]
		if shellBinaries[filepath.Base(bin)] {
			return fmt.Errorf("workflow-check-shell: %s: step %q exec check runs shell %q; exec checks run direct argv", source, s.ID, bin)
		}
		if filepath.IsAbs(bin) {
			return fmt.Errorf("workflow-check-path-escape: %s: step %q exec check binary %q is absolute; use a relative path inside the workflow", source, s.ID, bin)
		}
		clean := path.Clean(filepath.ToSlash(bin))
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("workflow-check-path-escape: %s: step %q exec check binary %q escapes the workflow directory", source, s.ID, bin)
		}
	default:
		return fmt.Errorf("workflow-check-mode: %s: step %q check mode must be \"exec\" or \"agent\", got %q", source, s.ID, spec.Mode)
	}
	if spec.Access == "write" {
		return fmt.Errorf("workflow-check-access: %s: step %q check must be read_only; a check cannot write", source, s.ID)
	}
	if spec.Access != "" && spec.Access != "read_only" {
		return fmt.Errorf("workflow-check-access: %s: step %q check access must be \"read_only\", got %q", source, s.ID, spec.Access)
	}
	return nil
}

// expandCheckStages turns each step's [steps.check] into its own <stage-id>.check
// node. The check node follows its parent. Pass-outcome edges from the parent start
// at the check node, so dependents wait for the check. A file-carrying edge
// (from_output) keeps the parent as its producer and adds the check node to
// requires_passed. A requires_passed entry naming the parent names the check node.
// The parent keeps its CheckSpec. The check node carries the parent's ID and
// checkpoint value and always runs read_only.
func expandCheckStages(stages []Stage, edges []Edge, source string) ([]Stage, []Edge, error) {
	ids := map[string]bool{}
	for _, s := range stages {
		ids[s.ID] = true
	}
	out := make([]Stage, 0, len(stages)*2)
	outEdges := append([]Edge(nil), edges...)
	for _, s := range stages {
		if s.Check == nil {
			out = append(out, s)
			continue
		}
		if err := validateCheckSpec(s, source); err != nil {
			return nil, nil, err
		}
		checkID := s.ID + ".check"
		if ids[checkID] {
			return nil, nil, fmt.Errorf("workflow-duplicate-id: %s: step %q check node %q collides with a declared step", source, s.ID, checkID)
		}
		ids[checkID] = true
		spec := s.Check
		// The check node is a liveness unit of its own, so without a step-level
		// check_timeout it takes the effective timeout of its spec (the default unless
		// [steps.check].timeout overrides it). The parent step itself gains nothing.
		checkTimeout, checkTimeoutDuration := s.CheckTimeout, s.CheckTimeoutDuration
		if checkTimeout == "" {
			checkTimeout, checkTimeoutDuration = spec.Timeout, spec.TimeoutDuration
		}
		// The parent keeps its CheckSpec: checkloop reads it from the declared stage.
		out = append(out, s)
		out = append(out, Stage{
			ID:                      checkID,
			Kind:                    "check",
			Parent:                  s.ID,
			Seat:                    spec.Seat,
			Access:                  "read_only",
			Scope:                   s.Scope,
			Checkpoint:              s.Checkpoint,
			Check:                   spec,
			Prompt:                  spec.Prompt,
			DescriptionFile:         spec.DescriptionFile,
			ResolvedDescriptionFile: spec.ResolvedDescriptionFile,
			PromptMode:              spec.PromptMode,
			PromptBytes:             spec.PromptBytes,
			CheckTimeout:            checkTimeout,
			CheckTimeoutDuration:    checkTimeoutDuration,
			Needs:                   []string{s.ID},
		})
		for i := range outEdges {
			e := &outEdges[i]
			// A requires_passed entry naming the parent names the check node instead.
			for j, id := range e.RequiresPassed {
				if id == s.ID {
					rp := append([]string(nil), e.RequiresPassed...)
					rp[j] = checkID
					e.RequiresPassed = rp
				}
			}
			if e.From != s.ID {
				continue
			}
			passOutcome := e.WhenOutcome == "" || e.WhenOutcome == "pass"
			if e.FromOutput != "" {
				// A file-carrying pass edge still starts at the producer and waits for
				// its check. A fail-outcome edge does not wait for the check. The check
				// node is listed at most once.
				if passOutcome && !containsID(e.RequiresPassed, checkID) {
					e.RequiresPassed = append(append([]string(nil), e.RequiresPassed...), checkID)
				}
			} else if passOutcome {
				e.From = checkID
			}
		}
		outEdges = append(outEdges, Edge{From: s.ID, To: checkID})
	}
	return out, outEdges, nil
}

func containsID(ids []string, id string) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
