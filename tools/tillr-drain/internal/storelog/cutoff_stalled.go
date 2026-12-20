package storelog

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/event"
)

const (
	// CutoffStalledKind records that a milestone cutoff is active while stuck holds remain above it
	// and nothing runs or is ready anywhere in the loop.
	CutoffStalledKind = "drain.cutoff-stalled"
	// CutoffStalledClearedKind records that the cutoff-stalled condition cleared.
	CutoffStalledClearedKind = "drain.cutoff-stalled-cleared"
)

func init() {
	for _, kind := range []string{CutoffStalledKind, CutoffStalledClearedKind} {
		if err := event.Register(kind, drainmodel.Utility); err != nil {
			panic(err)
		}
	}
}

// CutoffStalledFact is the payload of a drain.cutoff-stalled event.
type CutoffStalledFact struct {
	SessionID    string   `json:"session_id,omitempty"`
	Cutoff       string   `json:"cutoff"`
	Running      int      `json:"running"`
	Ready        int      `json:"ready"`
	StuckHeld    int      `json:"stuck_held"`
	Blocked      int      `json:"blocked"`
	BelowHeld    int      `json:"below_held"`
	LoopRunning  int      `json:"loop_running"`
	LoopReady    int      `json:"loop_ready"`
	StuckHeldIDs []string `json:"stuck_held_ids,omitempty"`
}

// RecordCutoffStalled records a drain.cutoff-stalled or drain.cutoff-stalled-cleared transition
// sample in telemetry.db when the condition changes from the latest sample. It never writes
// state.db, like RecordSlotIdle.
func RecordCutoffStalled(ctx context.Context, storePath, sessionID string, stalled bool, fact CutoffStalledFact, at time.Time) (bool, error) {
	if storePath == "" {
		return false, nil
	}
	id := sessionID
	if id == "" {
		id = "loop"
	}
	fact.SessionID = id
	last, lastKind, err := latestCutoffSample(ctx, storePath)
	if err != nil {
		return false, err
	}
	// An update to a continuing stall (the stuck count or the named IDs changed) is recorded at the
	// stall's original start time, so the watch rule's wait, measured from the newest stalled
	// sample, is not restarted by blocker churn. The payload carries the current blockers.
	var stallStart time.Time
	if stalled && lastKind == CutoffStalledKind {
		if sameStalledBlockers(last, fact) {
			return false, nil
		}
		stallStart = time.UnixMilli(last.TS)
	}
	if !stalled && lastKind != CutoffStalledKind {
		return false, nil
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if !stallStart.IsZero() {
		at = stallStart
	}
	kind := CutoffStalledClearedKind
	var body []byte
	if stalled {
		kind = CutoffStalledKind
		body, err = json.Marshal(fact)
	} else {
		body, err = json.Marshal(CutoffStalledFact{SessionID: id, Cutoff: fact.Cutoff})
	}
	if err != nil {
		return false, err
	}
	if _, err := telemetrydb.AppendSample(ctx, storePath, telemetrydb.Sample{
		TS:         at.UTC().UnixMilli(),
		Kind:       kind,
		ObjectType: "session",
		ObjectID:   id,
		SubjectKey: id,
		Payload:    body,
	}); err != nil {
		return false, err
	}
	return true, nil
}

// sameStalledBlockers reports whether the last stalled sample already names the same cutoff,
// stuck count and stuck item IDs as fact. A stall whose stuck count or set changed is re-recorded
// so the alert reports the current count and the items that block the cutoff now.
func sameStalledBlockers(last telemetrydb.Sample, fact CutoffStalledFact) bool {
	var prev CutoffStalledFact
	if json.Unmarshal(last.Payload, &prev) != nil {
		return false
	}
	if prev.Cutoff != fact.Cutoff || prev.StuckHeld != fact.StuckHeld || len(prev.StuckHeldIDs) != len(fact.StuckHeldIDs) {
		return false
	}
	for i := range prev.StuckHeldIDs {
		if prev.StuckHeldIDs[i] != fact.StuckHeldIDs[i] {
			return false
		}
	}
	return true
}

// latestCutoffSample returns the newest cutoff-stalled or cutoff-stalled-cleared sample and its
// kind, or an empty sample and "" when none exists.
func latestCutoffSample(ctx context.Context, storePath string) (telemetrydb.Sample, string, error) {
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		return telemetrydb.Sample{}, "", err
	}
	defer r.Close()
	var (
		last     telemetrydb.Sample
		lastKind string
		lastSeq  int64 = -1
	)
	for _, kind := range []string{CutoffStalledKind, CutoffStalledClearedKind} {
		sample, ok, err := r.Latest(ctx, kind)
		if err != nil {
			return telemetrydb.Sample{}, "", err
		}
		if ok && sample.Seq > lastSeq {
			last, lastKind, lastSeq = sample, kind, sample.Seq
		}
	}
	return last, lastKind, nil
}
