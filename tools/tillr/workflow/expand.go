package workflow

import "fmt"

// expandCheckStages turns each step's [steps.check] into its own <stage-id>.check
// node. The check node follows its parent. Pass-outcome edges from the parent start
// at the check node, so dependents wait for the check. A file-carrying edge
// (from_output) keeps the parent as its producer and adds the check node to
// requires_passed. A requires_passed entry naming the parent names the check node.
// The parent keeps its CheckSpec.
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
		checkID := s.ID + ".check"
		if ids[checkID] {
			return nil, nil, fmt.Errorf("workflow-duplicate-id: %s: step %q check node %q collides with a declared step", source, s.ID, checkID)
		}
		ids[checkID] = true
		spec := s.Check
		// The parent keeps its CheckSpec: checkloop reads it from the declared stage.
		out = append(out, s)
		out = append(out, Stage{
			ID:                      checkID,
			Kind:                    "check",
			Seat:                    spec.Seat,
			Access:                  spec.Access,
			Scope:                   s.Scope,
			Check:                   spec,
			Prompt:                  spec.Prompt,
			DescriptionFile:         spec.DescriptionFile,
			ResolvedDescriptionFile: spec.ResolvedDescriptionFile,
			PromptMode:              spec.PromptMode,
			PromptBytes:             spec.PromptBytes,
			CheckTimeout:            s.CheckTimeout,
			CheckTimeoutDuration:    s.CheckTimeoutDuration,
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
