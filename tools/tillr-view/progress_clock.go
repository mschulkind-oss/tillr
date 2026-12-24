package main

import (
	"time"

	"github.com/mschulkind-oss/tillr/forwardprogress"
)

// progressClock is the JSON projection of the runner's four native fields. Keep the
// projection spelling snake_case while the native runner sidecar keeps camelCase.
type progressClock struct {
	CurrentRequestAt *string `json:"current_request_at"`
	LastRequestAt    *string `json:"last_request_at"`
	LastProgressAt   *string `json:"last_progress_at"`
	Phase            string  `json:"phase"`
}

func projectProgressClock(logPath string, now time.Time) (*progressClock, string) {
	snapshot, ok := forwardprogress.ReadLog(logPath)
	if !ok {
		return nil, ""
	}
	return &progressClock{
		CurrentRequestAt: snapshot.CurrentRequestAt,
		LastRequestAt:    snapshot.LastRequestAt,
		LastProgressAt:   snapshot.LastProgressAt,
		Phase:            snapshot.Phase,
	}, forwardprogress.FormatCell(snapshot, now)
}
