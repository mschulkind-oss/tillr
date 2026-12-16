package checkloop

import (
	"fmt"
	"time"

	drainworkflow "github.com/mschulkind-oss/tillr-drain/workflow"
	workflowir "github.com/mschulkind-oss/tillr/workflow"
)

// RequestFor converts the drain's persisted workflow stage into an orchestrator
// request. It deliberately keeps check-stage interpretation outside drain/.
func RequestFor(stage drainworkflow.WorkflowStage, stages []drainworkflow.WorkflowStage, writer, digest string) (Request, bool, error) {
	req := Request{StageID: stage.ID, InputDigest: digest, Writer: writer}
	if stage.Check != nil {
		req.Spec = *stage.Check
		return req, true, nil
	}
	if stage.Kind != "check_group" {
		return Request{}, false, nil
	}
	if len(stage.Children) == 0 {
		return Request{}, true, fmt.Errorf("checkloop: check group %q has no children", stage.ID)
	}
	byID := make(map[string]drainworkflow.WorkflowStage, len(stages))
	for _, candidate := range stages {
		byID[candidate.ID] = candidate
	}
	for _, id := range stage.Children {
		child, ok := byID[id]
		if !ok {
			return Request{}, true, fmt.Errorf("checkloop: check group %q references unknown child %q", stage.ID, id)
		}
		spec := workflowir.CheckSpec{
			Mode: "agent", Seat: child.Seat, Access: child.Access, Prompt: child.Prompt,
			SandboxProbe: stage.SandboxProbe, Timeout: workflowir.DefaultCheckTimeoutString,
			TimeoutDuration: workflowir.DefaultCheckTimeout, InfraRetryMax: workflowir.DefaultInfraRetryMax,
			InfraBackoff:          append([]string(nil), workflowir.DefaultInfraBackoff...),
			InfraBackoffDurations: []time.Duration{10 * time.Second, 30 * time.Second, 90 * time.Second},
			MalformedRetryMax:     workflowir.DefaultMalformedRetryMax,
		}
		if child.Check != nil {
			spec = *child.Check
		}
		if spec.SandboxProbe == "" {
			spec.SandboxProbe = stage.SandboxProbe
		}
		req.Readers = append(req.Readers, Reader{ID: id, Spec: spec})
	}
	req.RepairActorOrder = append([]string(nil), stage.RepairActorOrder...)
	return req, true, nil
}
