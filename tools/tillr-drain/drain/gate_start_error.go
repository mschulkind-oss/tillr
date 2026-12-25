package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-gate/gate"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// gateErrorTriage reads the bounded triage log(s) named by the run's gate.verdict
// record so the drain can tell a gate program that could not start (for example,
// python3 unable to open a moved script in the candidate's tree) from a gate that
// was interrupted mid-run.
func (s *ProcessSteps) gateErrorTriage(candidate Candidate) string {
	if s.Root == "" || candidate.RunID == "" {
		return ""
	}
	runDir := RunDir(s.Root, candidate.RunID)
	raw, err := os.ReadFile(filepath.Join(runDir, GateVerdictRecord))
	if err != nil {
		return ""
	}
	_, v, err := gate.DecodeVerdict(raw)
	if err != nil {
		return ""
	}
	if gateRecordBindingConflict(candidate, runDir, s.Root) != "" {
		return ""
	}
	var parts []string
	for _, c := range v.Checks {
		if c.LogRef == "" {
			continue
		}
		raw, err := os.ReadFile(c.LogRef)
		if err != nil && !filepath.IsAbs(c.LogRef) {
			raw, err = os.ReadFile(filepath.Join(runDir, c.LogRef))
		}
		if err == nil && len(raw) > 0 {
			parts = append(parts, string(raw))
		}
	}
	return strings.Join(parts, "\n")
}

const gateStartErrorPrefix = "the gate program could not start against this candidate: "

// gateStartErrorDetail reports the hold detail when the gate program could not start
// against this candidate (so gating the same commit again cannot reach a different
// answer). It returns "" when the gate was interrupted or failed after starting.
func gateStartErrorDetail(stderr, triage string) string {
	msg := gateStartError(stderr, triage)
	if msg == "" {
		return ""
	}
	return gateStartErrorPrefix + msg
}

func isGateStartErrorDetail(detail string) bool {
	return strings.HasPrefix(detail, gateStartErrorPrefix)
}

var gateProgressMarkers = []string{"fork-check:", "triage ", "tillr-gate checks:"}

func gateStartError(stderr, triage string) string {
	// A gate killed by a signal was interrupted, not unable to start: keep it
	// as gate-no-verdict so the next pass gates the same candidate again.
	if strings.Contains(strings.ToLower(stderr), "killed by a signal") ||
		strings.Contains(strings.ToLower(triage), "killed by a signal") {
		return ""
	}
	for _, raw := range strings.Split(stderr, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		if strings.Contains(lower, "could not be started:") ||
			(strings.Contains(lower, "installed tillr-gate runner ") && strings.Contains(lower, " is missing or not a regular file")) ||
			strings.Contains(lower, "cannot locate tillr-gate installation for ") ||
			strings.Contains(lower, "tillr_install_root must be absolute:") ||
			strings.Contains(lower, "tillr-gate is not on path") {
			return line
		}
	}
	var triageBody []string
	judgingStarted := false
	for _, raw := range strings.Split(triage, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "tillr-gate: gate program ") || strings.HasPrefix(line, "watchdog CPU source: ") {
			continue
		}
		for _, marker := range gateProgressMarkers {
			if strings.HasPrefix(line, marker) {
				judgingStarted = true
				break
			}
		}
		triageBody = append(triageBody, line)
	}
	if !judgingStarted {
		for _, line := range triageBody {
			if isGateStartErrorLine(line) {
				return line
			}
		}
	}
	for _, raw := range strings.Split(stderr, "\n") {
		line := strings.TrimSpace(raw)
		if line != "" && isGateStartErrorLine(line) {
			return line
		}
	}
	return ""
}

func isGateStartErrorLine(line string) bool {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "can't open file '") ||
		strings.Contains(lower, ": cannot open ") ||
		strings.Contains(lower, ": can't open ") ||
		strings.Contains(lower, "cannot find module '") ||
		strings.Contains(lower, "executable file not found") {
		return true
	}
	if strings.Contains(lower, "fork/exec ") &&
		(strings.Contains(lower, ": no such file or directory") ||
			strings.Contains(lower, ": permission denied") ||
			strings.Contains(lower, ": exec format error")) {
		return true
	}
	return isShellStartError(lower)
}

func isShellStartError(lower string) bool {
	prog, rest, ok := strings.Cut(lower, ":")
	if !ok {
		return false
	}
	base := filepath.Base(strings.TrimSpace(prog))
	switch base {
	case "sh", "dash", "bash", "zsh", "env":
	default:
		return false
	}
	return strings.Contains(rest, ": no such file or directory") ||
		strings.Contains(rest, ": permission denied") ||
		strings.Contains(rest, ": is a directory") ||
		strings.Contains(rest, ": not found")
}

// releaseChangedCandidateGateFaults clears a gate-harness-error hold once the item's
// pending candidate carries a different commit than the one whose gate could not start.
// The same commit stays held until an operator clears the hold or supersedes it.
func (l *Loop) releaseChangedCandidateGateFaults(ctx context.Context) error {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var toClear []ItemFault
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		toClear, err = changedCandidateGateFaults(tx)
		return err
	})
	r.Close()
	if err != nil || len(toClear) == 0 {
		return err
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	return st.WriteTx(ctx, func(tx *store.Tx) error {
		current, err := changedCandidateGateFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range current {
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
		}
		return nil
	})
}

func changedCandidateGateFaults(r *store.Reader) ([]ItemFault, error) {
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	if len(faults) == 0 {
		return nil, nil
	}
	works, err := readPending(r)
	if err != nil {
		return nil, err
	}
	var out []ItemFault
	for id, f := range faults {
		if f.Reason != StopGateHarnessError {
			continue
		}
		faultHead := gateFaultCandidateHead(f.WorkerHeadSHA, f.HeadSHA)
		if faultHead == "" {
			continue
		}
		w := works[id]
		if w == nil || w.Done || w.Candidate == nil {
			continue
		}
		pendingHead := gateFaultCandidateHead(w.Candidate.WorkerHeadSHA, w.Candidate.HeadSHA)
		if pendingHead != "" && pendingHead != faultHead {
			out = append(out, f)
		}
	}
	return out, nil
}

func gateFaultCandidateHead(workerHead, head string) string {
	if workerHead != "" {
		return workerHead
	}
	return head
}

// recordGateStartFailed raises the gate-start-failed alarm the first time a gate cannot
// start (or when the cause changes while the alarm is active).
func (l *Loop) recordGateStartFailed(ctx context.Context, c Candidate, detail string) {
	if l.cfg.Store == "" || detail == "" {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: could not record %s alarm for %s: %v\n", alarms.GateStartFailed, c.ItemID, err)
		return
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var activeDetail string
		err := tx.Reader().QueryRow(`SELECT coalesce(json_extract(payload,'$.detail'), '')
FROM events
WHERE kind = ?
 AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)
ORDER BY seq DESC LIMIT 1`, alarms.GateStartFailedKind, alarms.GateStartClearedKind).Scan(&activeDetail)
		if err == nil && activeDetail == detail {
			return nil
		}
		payload, err := json.Marshal(map[string]any{
			"item_id": c.ItemID,
			"run_id":  c.RunID,
			"lane_id": c.LaneID,
			"detail":  detail,
		})
		if err != nil {
			return err
		}
		id := "gate"
		_, err = tx.Append(event.Event{
			Kind:       alarms.GateStartFailedKind,
			ObjectType: "gate",
			ObjectID:   &id,
			At:         l.cfg.Now().UTC(),
			Payload:    payload,
		})
		return err
	}); err != nil {
		l.reportf("loop: could not record %s alarm for %s: %v\n", alarms.GateStartFailed, c.ItemID, err)
	}
}

// clearGateStartFailed clears an active gate-start-failed alarm once a gate starts.
func (l *Loop) clearGateStartFailed(ctx context.Context) {
	if l.cfg.Store == "" {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return
	}
	defer s.Close()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		var active int
		err := tx.Reader().QueryRow(`SELECT COUNT(*)
FROM events
WHERE kind = ?
 AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)`,
			alarms.GateStartFailedKind, alarms.GateStartClearedKind).Scan(&active)
		if err != nil || active == 0 {
			return err
		}
		id := "gate"
		_, err = tx.Append(event.Event{
			Kind:       alarms.GateStartClearedKind,
			ObjectType: "gate",
			ObjectID:   &id,
			At:         l.cfg.Now().UTC(),
			Payload:    []byte("{}"),
		})
		return err
	})
}

func (l *Loop) recordAlarmEvent(ctx context.Context, alarmKind, objectType, objectID, failedKind, clearedKind, detail string, extra map[string]any) {
	if l.cfg.Store == "" {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		l.reportf("loop: could not record %s alarm: %v\n", alarmKind, err)
		return
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var activeDetail string
		err := tx.Reader().QueryRow(`SELECT coalesce(json_extract(payload,'$.detail'), '')
FROM events
WHERE kind = ?
 AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)
ORDER BY seq DESC LIMIT 1`, failedKind, clearedKind).Scan(&activeDetail)
		if err == nil && activeDetail == detail {
			return nil
		}
		fields := map[string]any{"detail": detail}
		for k, v := range extra {
			fields[k] = v
		}
		payload, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		id := objectID
		_, err = tx.Append(event.Event{
			Kind:       failedKind,
			ObjectType: objectType,
			ObjectID:   &id,
			At:         l.cfg.Now().UTC(),
			Payload:    payload,
		})
		return err
	}); err != nil {
		l.reportf("loop: could not record %s alarm: %v\n", alarmKind, err)
	}
}

func (l *Loop) clearAlarmEvent(ctx context.Context, objectType, objectID, failedKind, clearedKind string) {
	if l.cfg.Store == "" {
		return
	}
	s, err := store.Open(ctx, l.cfg.Store, false)
	if err != nil {
		return
	}
	defer s.Close()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		var active int
		err := tx.Reader().QueryRow(`SELECT COUNT(*)
FROM events
WHERE kind = ?
 AND seq > COALESCE((SELECT seq FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1), 0)`,
			failedKind, clearedKind).Scan(&active)
		if err != nil || active == 0 {
			return err
		}
		id := objectID
		_, err = tx.Append(event.Event{
			Kind:       clearedKind,
			ObjectType: objectType,
			ObjectID:   &id,
			At:         l.cfg.Now().UTC(),
			Payload:    []byte("{}"),
		})
		return err
	})
}

func (l *Loop) recordSideDutyFailure(ctx context.Context, duty, detail string) {
	if err := recordSideDutyEvent(ctx, l.cfg.Store, l.cfg.Now().UTC(), duty, detail, true); err != nil {
		l.reportf("loop: could not record side-duty %s alarm: %v\n", duty, err)
	}
}

func (l *Loop) clearSideDutyFailure(ctx context.Context, duty string) {
	_ = recordSideDutyEvent(ctx, l.cfg.Store, l.cfg.Now().UTC(), duty, "", false)
}

func recordSideDutyEvent(ctx context.Context, storePath string, at time.Time, duty, detail string, failed bool) error {
	if storePath == "" || duty == "" {
		return nil
	}
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var activeDetail string
		err := tx.Reader().QueryRow(`SELECT coalesce(json_extract(payload,'$.detail'), '')
FROM events
WHERE kind = ? AND coalesce(object_id, '') = ?
 AND seq > COALESCE((
   SELECT MAX(c.seq) FROM events c
   WHERE c.kind = ? AND coalesce(c.object_id, '') = ?
 ), 0)
ORDER BY seq DESC LIMIT 1`, alarms.SideDutyFailedKind, duty, alarms.SideDutyClearedKind, duty).Scan(&activeDetail)
		active := err == nil
		if !failed {
			if !active {
				return nil
			}
			_, err = tx.Append(event.Event{
				Kind:       alarms.SideDutyClearedKind,
				ObjectType: "duty",
				ObjectID:   &duty,
				At:         at,
				Payload:    []byte("{}"),
			})
			return err
		}
		if active && activeDetail == detail {
			return nil
		}
		payload, err := json.Marshal(map[string]any{"duty": duty, "detail": detail})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       alarms.SideDutyFailedKind,
			ObjectType: "duty",
			ObjectID:   &duty,
			At:         at,
			Payload:    payload,
		})
		return err
	})
}

func isPiBackend(backend string) bool {
	return backend == "pi" || strings.HasPrefix(backend, "pi-")
}

func piSettledExitDefectDetail(rec run.Record) string {
	if !isPiBackend(rec.Backend) {
		return ""
	}
	if rec.EndingException != "" {
		return fmt.Sprintf("pi exit defect on %s (%s): %s", rec.RunID, rec.Backend, rec.EndingException)
	}
	if rec.EndCause == run.EndSettledIdle {
		return fmt.Sprintf("pi exit defect on %s (%s): pi did not exit after settling (end_cause=%s)", rec.RunID, rec.Backend, rec.EndCause)
	}
	return ""
}

func (l *Loop) observePiSettledExit(ctx context.Context, rec run.Record) {
	if !isPiBackend(rec.Backend) {
		return
	}
	if detail := piSettledExitDefectDetail(rec); detail != "" {
		l.recordAlarmEvent(ctx, alarms.PiSettledIdle, "backend", "pi",
			alarms.PiSettledIdleKind, alarms.PiSettledIdleClearedKind, detail, map[string]any{
				"run_id":     rec.RunID,
				"item_id":    rec.ItemID,
				"lane_id":    rec.LaneID,
				"backend":    rec.Backend,
				"end_cause":  rec.EndCause,
				"settled_at": rec.SettledAt,
			})
		return
	}
	if rec.State == run.StateExited && rec.EndCause == run.EndNormalExit && rec.EndingException == "" && (rec.ExitCode == nil || *rec.ExitCode == 0) {
		l.clearAlarmEvent(ctx, "backend", "pi", alarms.PiSettledIdleKind, alarms.PiSettledIdleClearedKind)
	}
}
