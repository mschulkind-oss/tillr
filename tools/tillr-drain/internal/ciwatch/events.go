package ciwatch

import (
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
)

const (
	// EventCIRun records a terminal hosted CI workflow run for a published commit.
	EventCIRun = "drain.ci-run"
	// EventCIProbeError records a transition into a CI probe failure state for a target.
	EventCIProbeError = "drain.ci-probe-error"
	// EventCIProbeOK records recovery from a CI probe failure state for a target.
	EventCIProbeOK = "drain.ci-probe-ok"
)

func init() {
	for _, kind := range []string{EventCIRun, EventCIProbeError, EventCIProbeOK} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// FailingJob describes one failing job in a multi-job hosted CI run.
type FailingJob struct {
	Job        string `json:"job"`
	Step       string `json:"step,omitempty"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"url,omitempty"`
}

// CIRunPayload is the JSON payload for drain.ci-run events.
type CIRunPayload struct {
	Subject            string       `json:"subject"`
	Target             string       `json:"target"`
	PublishedRef       string       `json:"published_ref"`
	DeliveryRef        string       `json:"delivery_ref,omitempty"`
	CommitSHA          string       `json:"commit_sha"`
	RunID              string       `json:"run_id"`
	Workflow           string       `json:"workflow,omitempty"`
	URL                string       `json:"url,omitempty"`
	StartedAt          string       `json:"started_at,omitempty"`
	CompletedAt        string       `json:"completed_at,omitempty"`
	ObservedAt         string       `json:"observed_at"`
	Conclusion         string       `json:"conclusion"`
	FailingJob         string       `json:"failing_job,omitempty"`
	FailingStep        string       `json:"failing_step,omitempty"`
	FailingJobs        []FailingJob `json:"failing_jobs,omitempty"`
	FailureSummary     string       `json:"failure_summary,omitempty"`
	LogPath            string       `json:"log_path,omitempty"`
	FailureSignature   string       `json:"failure_signature,omitempty"`
	FailureKeys        []string     `json:"failure_keys,omitempty"`
	RepeatOfUnfixed    bool         `json:"repeat_of_unfixed"`
	SupersededByCommit string       `json:"superseded_by_commit,omitempty"`
	SupersededByGreen  bool         `json:"superseded_by_green"`
	SupersedesFailure  bool         `json:"supersedes_failure"`
	RecurredAfterItem  string       `json:"recurred_after_item,omitempty"`
}

// CIProbeErrorPayload is the JSON payload for drain.ci-probe-error events.
type CIProbeErrorPayload struct {
	Subject       string `json:"subject"`
	Target        string `json:"target"`
	CommitSHA     string `json:"commit_sha,omitempty"`
	ExitCode      int    `json:"exit_code"`
	Reason        string `json:"reason"`
	StderrExcerpt string `json:"stderr_excerpt,omitempty"`
	ObservedAt    string `json:"observed_at"`
}

// CIProbeOKPayload is the JSON payload for drain.ci-probe-ok events.
type CIProbeOKPayload struct {
	Subject    string `json:"subject"`
	Target     string `json:"target"`
	CommitSHA  string `json:"commit_sha,omitempty"`
	ObservedAt string `json:"observed_at"`
}
