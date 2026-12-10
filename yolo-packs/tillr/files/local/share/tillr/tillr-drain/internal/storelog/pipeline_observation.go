package storelog

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

// PipelineObservation records the start and finish of a pipeline step in pipeline.jsonl.
// Pipeline observations are separate from completed command spans: an unfinished
// command has no exit code or duration, but its start must be readable immediately.
type PipelineObservation struct {
	Step         string `json:"step"`
	StartedAtMS  int64  `json:"started_at_ms"`
	FinishedAtMS *int64 `json:"finished_at_ms"`
	Outcome      string `json:"outcome,omitempty"`
	Error        string `json:"error,omitempty"`
}

// PipelineStart appends a started PipelineObservation for step to pipeline.jsonl.
func PipelineStart(root, runID, step string) (PipelineObservation, error) {
	observation := PipelineObservation{Step: step, StartedAtMS: time.Now().UnixMilli()}
	if root == "" {
		return observation, nil
	}
	if step == "graph" {
		previous, err := lastGraphObservation(root, runID)
		if err != nil {
			return observation, err
		}
		if previous.Step != "" {
			observation.StartedAtMS = previous.StartedAtMS
		}
	}
	return observation, drainmodel.AppendRunLine(root, runID, "pipeline.jsonl", observation)
}

// PipelineFinish stamps FinishedAtMS on observation and appends it to pipeline.jsonl.
func PipelineFinish(root, runID string, observation PipelineObservation) error {
	if root == "" {
		return nil
	}
	finished := time.Now().UnixMilli()
	observation.FinishedAtMS = &finished
	return drainmodel.AppendRunLine(root, runID, "pipeline.jsonl", observation)
}

// PipelineFinishWithOutcome stamps FinishedAtMS, Outcome, and Error on observation
// and appends it to pipeline.jsonl.
func PipelineFinishWithOutcome(root, runID string, observation PipelineObservation, outcome, errMsg string) error {
	observation.Outcome = outcome
	observation.Error = errMsg
	return PipelineFinish(root, runID, observation)
}

// LastOpenPipelineStep returns the last observation for step in pipeline.jsonl
// when it has not yet recorded FinishedAtMS.
func LastOpenPipelineStep(root, runID, step string) (PipelineObservation, bool, error) {
	if root == "" || runID == "" || step == "" {
		return PipelineObservation{}, false, nil
	}
	observation, err := lastStepObservation(root, runID, step)
	if err != nil {
		return PipelineObservation{}, false, err
	}
	if observation.Step != step || observation.FinishedAtMS != nil {
		return PipelineObservation{}, false, nil
	}
	return observation, true, nil
}

// PipelineCloseStep idempotently finishes an open observation for step with
// optional structured outcome and error detail.
func PipelineCloseStep(root, runID, step, outcome, errMsg string) error {
	if root == "" {
		return nil
	}
	observation, open, err := LastOpenPipelineStep(root, runID, step)
	if err != nil || !open {
		return err
	}
	return PipelineFinishWithOutcome(root, runID, observation, outcome, errMsg)
}

// PipelineCloseGraph idempotently finishes an open "graph" observation if none has finished.
// Closing is idempotent: replacement settlement supplies the missing finish, but
// a recorded finish remains the original command clock.
func PipelineCloseGraph(root, runID string) error {
	return PipelineCloseStep(root, runID, "graph", "", "")
}

func lastGraphObservation(root, runID string) (PipelineObservation, error) {
	return lastStepObservation(root, runID, "graph")
}

func lastStepObservation(root, runID, step string) (PipelineObservation, error) {
	raw, err := os.ReadFile(filepath.Join(drainmodel.RunDir(root, runID), "pipeline.jsonl"))
	if os.IsNotExist(err) {
		return PipelineObservation{}, nil
	}
	if err != nil {
		return PipelineObservation{}, err
	}
	var last PipelineObservation
	lines := bytes.Split(raw, []byte{'\n'})
	for _, line := range lines[:len(lines)-1] {
		if len(line) == 0 {
			continue
		}
		var observation PipelineObservation
		if err := json.Unmarshal(line, &observation); err != nil {
			return last, err
		}
		if observation.Step == step {
			last = observation
		}
	}
	return last, nil
}
