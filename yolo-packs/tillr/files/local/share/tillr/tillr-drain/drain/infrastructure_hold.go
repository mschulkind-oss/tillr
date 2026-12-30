package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/statedending"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	infrastructureFailureKind = "drain.infrastructure-failure"
)

func init() {
	if err := event.Register(infrastructureFailureKind, Utility); err != nil {
		panic(err)
	}
}

func providerTimeoutDetail(rec run.Record, log string) (string, bool) {
	if _, ok := statedending.IsProviderTimeoutRun(rec); !ok {
		return "", false
	}
	return "stalled (provider-timeout): " + infrastructureDetail(rec, log), true
}

func infrastructureDetail(rec run.Record, log string) string {
	cause := fmt.Sprintf("run %s on %s (%s)", rec.RunID, rec.Backend, rec.State)
	if rec.EndCause != "" {
		cause += ", " + rec.EndCause
	}
	if rec.ExitCode != nil {
		cause += fmt.Sprintf(", exit %d", *rec.ExitCode)
	}
	if words := infrastructureWords(rec, log); words != "" {
		cause += ": " + words
	}
	return cause
}

func infrastructureWords(rec run.Record, log string) string {
	if words := strings.TrimSpace(rec.AdapterFault); words != "" {
		return words
	}
	if words := strings.TrimSpace(rec.ProviderError); words != "" {
		return words
	}
	if words, ok := piTransportError(rec); ok {
		return words
	}
	if words := stderrSummary(rec.StderrTail); words != "" {
		return words
	}
	if words := lastWordLine(reportBody(log)); words != "" {
		return words
	}
	// An empty report body leaves the adapter's own diagnostic lines in the pinned raw log.
	return rawLogDiagnosticWords(rec.ArtifactRefs)
}

// reportBody returns what a run's words may come from. An extracted "# run report" carries
// synthetic metadata above its "---" separator (result: missing, complete: no, ...), which is
// not harness error text, so only the body below the separator is read.
func reportBody(log string) string {
	log = strings.TrimSpace(log)
	if !strings.HasPrefix(log, "# run report") {
		return log
	}
	lines := strings.Split(log, "\n")
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			return strings.Join(lines[i+1:], "\n")
		}
	}
	return ""
}

// lastWordLine returns the last line that carries a letter or digit. A separator such as "---"
// is not an ending's words, and two endings must not match on it.
func lastWordLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if hasWord(line) {
			return line
		}
	}
	return ""
}

func hasWord(line string) bool {
	return strings.IndexFunc(line, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) >= 0
}

// rawLogDiagnosticWords returns the last non-JSON word-bearing line of the pinned raw log.
// Adapter and harness diagnostics land there, while JSONL stream events are routine and are
// not an ending's words.
func rawLogDiagnosticWords(refs []run.ArtifactRef) string {
	const maxBytes = 500
	lines := strings.Split(rawLogTail(refs), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "{") || !hasWord(line) {
			continue
		}
		if len(line) > maxBytes {
			line = strings.ToValidUTF8(line[len(line)-maxBytes:], "")
		}
		return line
	}
	return ""
}

func stderrSummary(tail string) string {
	const (
		maxLines = 5
		maxBytes = 500
	)
	var lines []string
	for _, raw := range strings.Split(tail, "\n") {
		if line := strings.TrimSpace(raw); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	var fatal []string
	for _, line := range lines {
		lower := strings.ToLower(line)
		if strings.Contains(line, "FATAL ERROR:") || strings.Contains(lower, "heap out of memory") || strings.Contains(lower, "out of memory") {
			fatal = append(fatal, line)
		}
	}
	if len(fatal) > 0 {
		lines = fatal
	} else if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	const sep = " | "
	chosen := make([]string, 0, len(lines))
	total := 0
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		add := len(line)
		if len(chosen) > 0 {
			add += len(sep)
		}
		if len(chosen) > 0 && total+add > maxBytes {
			break
		}
		if len(chosen) == 0 && len(line) > maxBytes {
			line = strings.ToValidUTF8(line[len(line)-maxBytes:], "")
		}
		chosen = append(chosen, line)
		total += len(line)
		if len(chosen) > 1 {
			total += len(sep)
		}
	}
	for i, j := 0, len(chosen)-1; i < j; i, j = i+1, j-1 {
		chosen[i], chosen[j] = chosen[j], chosen[i]
	}
	return strings.Join(chosen, sep)
}

func isSessionIDCollision(text string) bool {
	text = strings.ToLower(text)
	return strings.Contains(text, "error: session id ") && strings.Contains(text, " is already in use")
}

func isSessionIDCollisionRecord(rec *run.Record) bool {
	if rec == nil {
		return false
	}
	return isSessionIDCollision(rec.AdapterFault) ||
		isSessionIDCollision(rec.ProviderError) ||
		isSessionIDCollision(rec.StderrTail)
}

// Resume only a recorded session on the same lane and route when its adapter
// supports a continuation. An exit before starting has no session to resume.
func canResumeInfrastructure(rec *run.Record, req *run.Request) bool {
	if rec == nil || req == nil || rec.State != run.StateExited || rec.LaneID != req.LaneID || rec.Backend != req.Backend ||
		rec.Route == "" || rec.Route != req.Route() || len(req.Command) == 0 {
		return false
	}
	capability, err := os.ReadFile(filepath.Join(filepath.Dir(req.Command[0]), "pause-kind"))
	if err != nil {
		return false
	}
	switch strings.TrimSpace(string(capability)) {
	case run.PauseAtGap, run.PauseWhereItStands:
		return designTranscriptAvailable(rec)
	default:
		return false
	}
}

// normalizeDispatchSession keeps the staged handle and launch mode as one claim. A UUID
// may reach a continuation only when the request actually resumes it; a fresh request
// must let staging mint its own UUID rather than reusing the lane's last session-id. It
// runs before stageComment, so the session a designer comment run records is kept.
func normalizeDispatchSession(req *run.Request, spec *StageSpec) {
	if req == nil || spec == nil {
		return
	}
	if req.FreshSession || (!req.Resume && !req.SessionTurn) {
		spec.SessionID = ""
	}
}

func (l *Loop) stageInfrastructureSession(ctx context.Context, d *Decision, spec *StageSpec) error {
	if d.InfrastructureFrom == "" {
		return nil
	}
	var rec *run.Record
	if err := l.readStore(ctx, func(r *store.Reader) error {
		var err error
		rec, err = terminalRecord(r, d.InfrastructureFrom)
		return err
	}); err != nil {
		return err
	}
	if isSessionIDCollisionRecord(rec) {
		// Claude rejects --session-id when that session already exists. A fresh dispatch
		// must not inherit the colliding handle from a conflict/objector continuation;
		// an empty spec makes staging mint the replacement UUID and the next request run
		// as a fresh attempt with the full brief.
		d.RunRequest.FreshSession = true
		d.RunRequest.SessionTurn = false
		d.RunRequest.ResumePrompt = ""
		spec.SessionID = ""
		// stageComment pins the designer session, so a desk run must drop that handle too.
		d.DesignerSessionID = ""
		if strings.HasPrefix(d.DesignerReason, "resumed-") {
			d.DesignerReason = "resume-failed"
		}
		d.WorkerSessionReason = "session-collision"
		return nil
	}
	if isStaleSessionRecord(rec) {
		// The harness no longer has the recorded session, so resuming it repeats the ending.
		// A fresh session with the full brief replaces it, as a colliding one does.
		d.RunRequest.FreshSession = true
		d.RunRequest.SessionTurn = false
		d.RunRequest.ResumePrompt = ""
		spec.SessionID = ""
		d.DesignerSessionID = ""
		if strings.HasPrefix(d.DesignerReason, "resumed-") {
			d.DesignerReason = "resume-failed"
		}
		d.WorkerSessionReason = "session-missing"
		return nil
	}
	if d.RunRequest.SessionTurn {
		return nil
	}
	// A restart for an unreadable report or a fresh session starts a new session for
	// either access: the recovered backend's session is not reused.
	if d.UnreadReportRestart || d.RunRequest.FreshSession {
		return nil
	}
	if !canResumeInfrastructure(rec, d.RunRequest) {
		return nil
	}
	session, err := ReadSessionID(RunDir(l.cfg.Root, rec.RunID))
	if err != nil || session == "" {
		return err
	}
	spec.SessionID = session
	d.RunRequest.SessionTurn = true
	d.RunRequest.ResumePrompt = "The backend has recovered. Continue this work on the same backend after the failure of " + rec.RunID + ". Check the current checkout before proceeding."
	d.WorkerSessionReason = "resumed-worker"
	return nil
}

func (l *Loop) countInfrastructureFailure(result *LoopResult, itemID string) {
	l.mu.Lock()
	result.InfraFailures++
	l.infraStreak++
	streak := l.infraStreak
	l.mu.Unlock()
	l.reportf("loop: %s failed in the infrastructure class (%d consecutive)\n", itemID, streak)
}

type infrastructureFailure struct {
	RunID        string `json:"run_id"`
	Backend      string `json:"backend"`
	Node         string `json:"node"`
	Cause        string `json:"cause"`
	Words        string `json:"words"`
	Detail       string `json:"detail"`
	Collision    bool   `json:"session_collision,omitempty"`
	FreshSession bool   `json:"fresh_session,omitempty"`
	StaleSession bool   `json:"stale_session,omitempty"`
}

func readRecordedInfrastructureFailure(r *store.Reader, itemID, field, value string) (infrastructureFailure, error) {
	var failure infrastructureFailure
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? AND json_extract(payload, ?)=? ORDER BY seq DESC LIMIT 1`, infrastructureFailureKind, itemID, field, value).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return failure, nil
	}
	if err != nil {
		return failure, err
	}
	err = json.Unmarshal(raw, &failure)
	return failure, err
}

func isBackendFailure(rec run.Record, log string) bool {
	_, _, reset, refusal := refusedWindow(rec)
	return ClassifyAttempt(rec, log) == AttemptInfrastructure && (!refusal || reset.IsZero())
}

func isBackendFailureFor(d Decision, rec run.Record, log string) bool {
	_, _, reset, refusal := refusedWindow(rec)
	return classifyDecisionAttempt(d, rec, log) == AttemptInfrastructure && (!refusal || reset.IsZero())
}

// isStaleSessionEnding reports whether a run that resumed a recorded session ended because
// the harness no longer has that session. Retrying the same id repeats the same ending, so it
// is the item's stale session, not a broken backend: it is never a repeat of an infrastructure
// failure, and it is not counted toward the infrastructure streak.
func isStaleSessionEnding(d Decision, rec run.Record, log string) bool {
	if d.RunRequest == nil || d.RunRequest.FreshSession || !(d.RunRequest.Resume || d.RunRequest.SessionTurn) {
		return false
	}
	return internalplanner.IsMissingSessionFailure(rec, log)
}

// isStaleSessionRecord reports whether a saved ending that the retry resumes is a stale session.
func isStaleSessionRecord(rec *run.Record) bool {
	return rec != nil && internalplanner.IsMissingSessionFailure(*rec, logTail(rec.ArtifactRefs))
}

// Record the measured words at settlement. Compare failures of the same execution
// slot, not unrelated nodes. Clearing the item fault starts a new comparison.
func (l *Loop) recordInfrastructureFailure(ctx context.Context, d Decision, rec run.Record, log string) (bool, error) {
	if !isBackendFailureFor(d, rec, log) {
		return false, nil
	}
	unknownFace := isUnknownFaceFailure(rec, log)
	if unknownFace && l.rollBlocksDispatch() {
		return false, nil
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return false, err
	}
	defer s.Close()
	failure := infrastructureFailure{
		RunID: rec.RunID, Backend: rec.Backend, Node: d.Seat,
		Cause: rec.State + ":" + rec.EndCause, Words: normalizeEvidence(infrastructureWords(rec, log), rec.RunID),
		Detail: infrastructureDetail(rec, log), Collision: isSessionIDCollisionRecord(&rec) || isSessionIDCollision(log),
		StaleSession: isStaleSessionEnding(d, rec, log),
	}
	if d.RunRequest != nil {
		failure.Node += ":" + d.RunRequest.Node
		failure.FreshSession = d.RunRequest.FreshSession
	}
	if rec.ExitCode != nil {
		failure.Cause += fmt.Sprintf(":%d", *rec.ExitCode)
	}
	held := false
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if unknownFace {
			pending, err := rollPendingAt(tx.Reader(), 0)
			if err != nil || pending {
				return err
			}
		}
		var raw []byte
		err := tx.QueryRow(`SELECT payload FROM events
 WHERE kind=? AND object_id=? AND json_extract(payload,'$.node')=?
 AND (json_extract(payload,'$.run_id')=? OR seq > COALESCE((SELECT max(seq) FROM events
 WHERE kind=? AND object_id=? AND json_extract(payload,'$.reason')=?),0))
 ORDER BY seq DESC LIMIT 1`, infrastructureFailureKind, d.ItemID, failure.Node, failure.RunID, itemFaultClearedKind, d.ItemID, ReasonInfrastructureRepeat).Scan(&raw)
		var prior infrastructureFailure
		if err == nil {
			if err := json.Unmarshal(raw, &prior); err != nil {
				return err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if prior.RunID == failure.RunID {
			faults, err := ReadItemFaults(tx.Reader())
			held = faults[d.ItemID].Reason == ReasonInfrastructureRepeat
			return err
		}
		if err := appendEffectOn(tx, infrastructureFailureKind, "item", d.ItemID, failure, l.cfg.Now()); err != nil {
			return err
		}
		if failure.StaleSession {
			// The retry starts a fresh session (stageInfrastructureSession), so this ending
			// is recoverable and never a repeat of the one before it.
			return nil
		}
		if failure.Collision && (!failure.FreshSession || !prior.Collision) {
			return nil
		}
		if failure.Collision {
			held = true
			return l.holdItemFaultTx(tx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID}, ReasonInfrastructureRepeat,
				"session-id collision persisted after a fresh UUID: "+prior.Detail+"; "+failure.Detail)
		}
		if rec.EndCause == run.EndAdapterFault {
			// The adapter failed on a well-formed call; trying again would repeat it. The
			// first such ending holds the item for the operator.
			held = true
			return l.holdItemFaultTx(tx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID}, ReasonInfrastructureRepeat,
				"adapter fault: "+failure.Detail)
		}
		if detail, isTimeout := providerTimeoutDetail(rec, log); isTimeout {
			// tillr-run already exhausted its provider-timeout retries before exiting with
			// a terminal provider timeout; hold immediately with an explicit stalled
			// provider-timeout detail rather than looping or falling into silent run-unjudged.
			held = true
			return l.holdItemFaultTx(tx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID}, ReasonInfrastructureRepeat,
				detail)
		}
		if prior.RunID == "" || prior.Backend != failure.Backend || prior.Cause != failure.Cause || prior.Words != failure.Words {
			return nil
		}
		held = true
		return l.holdItemFaultTx(tx, Candidate{ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID}, ReasonInfrastructureRepeat,
			"identical infrastructure endings: "+prior.Detail+"; "+failure.Detail)
	})
	return held, err
}

// infraRecoveryEvidence is the qualifying post-failure evidence that reopened a backend.
type infraRecoveryEvidence struct {
	Kind  string // "backend-probe" or "backend-outcome"
	Seq   int64
	Probe policy.BackendProbePayload
}

// infraClearedFact is the part of an earlier item-fault clear this pass compares against.
type infraClearedFact struct {
	Seq                                        int64
	By, AutoClear, Backend, Node, Cause, Words string
	InputsDigest                               string
	SessionCollision                           bool
}

// infraRecoveredClear is one active infrastructure-repeat fault whose backend has recovered.
type infraRecoveredClear struct {
	Fault    ItemFault
	Failure  infrastructureFailure
	Recovery infraRecoveryEvidence
	Work     *pendingWork
}

// releaseRecoveredInfrastructureRepeatFaults clears an active infrastructure-repeat fault once its
// recorded backend has reopened on qualifying evidence after the failing run (D-OD21). It never fails
// over, never counts retries, and never reads elapsed time. A returning identical fault needs a
// changed-inputs or manual probe; see infraRecoveryQualifies.
func (l *Loop) releaseRecoveredInfrastructureRepeatFaults(ctx context.Context) error {
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	hasRepeat := false
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		faults, err := ReadItemFaults(tx)
		if err != nil {
			return err
		}
		for _, f := range faults {
			if f.Reason == ReasonInfrastructureRepeat && f.RunID != "" {
				hasRepeat = true
				break
			}
		}
		return nil
	})
	r.Close()
	if err != nil || !hasRepeat {
		return err
	}
	// Persist unsaved run.finish events before evaluating recovery so infraRecovery and
	// latestItemBackendNonInfraSeq see the same outcomes as readInfrastructureClosedFrom.
	if err := RecordBackendOutcomes(ctx, l.cfg.Store); err != nil {
		return err
	}
	r, err = store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var candidates []infraRecoveredClear
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		var err error
		candidates, err = l.recoveredInfrastructureClears(tx)
		return err
	})
	r.Close()
	if err != nil || len(candidates) == 0 {
		return err
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []infraRecoveredClear
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		// recoveredInfrastructureClears keeps a fault held while its backend reads closed: a
		// recovery record alone does not reopen the backend.
		current, err := l.recoveredInfrastructureClears(tx.Reader())
		if err != nil {
			return err
		}
		for _, c := range current {
			if err := l.clearInfrastructureRepeatTx(tx, c, at); err != nil {
				return err
			}
			cleared = append(cleared, c)
		}
		return nil
	})
	if err == nil {
		for _, c := range cleared {
			l.reportf("loop: cleared %s hold on %s: backend %s recovered (%s)\n",
				ReasonInfrastructureRepeat, c.Fault.ItemID, c.Failure.Backend, c.Recovery.Kind)
		}
	}
	return err
}

func (l *Loop) clearInfrastructureRepeatTx(tx *store.Tx, c infraRecoveredClear, at time.Time) error {
	f := c.Fault
	extra := map[string]any{
		autoClearField:      infrastructureRepeatAutoClearKind,
		"effective_run_id":  f.RunID,
		"effective_lane_id": f.LaneID,
		"backend":           c.Failure.Backend,
		"node":              c.Failure.Node,
		"cause":             c.Failure.Cause,
		"words":             c.Failure.Words,
		"recovery_kind":     c.Recovery.Kind,
		"recovery_seq":      c.Recovery.Seq,
	}
	if c.Failure.Collision {
		extra["session_collision"] = true
	}
	if c.Recovery.Kind == "backend-probe" {
		extra["inputs_digest"] = c.Recovery.Probe.InputsDigest
	}
	if err := clearItemFaultWith(tx, f, at, "drain", extra); err != nil {
		return err
	}
	return l.releaseInactiveExaminationTx(tx, c.Work, at)
}

// recoveredInfrastructureClears lists the active infrastructure-repeat faults that may clear now.
// Faults with an explicit item clearing fact stay with clearLandedItemFaults.
func (l *Loop) recoveredInfrastructureClears(r *store.Reader) ([]infraRecoveredClear, error) {
	return l.recoveredInfrastructureClearsWithClosed(r, nil)
}

func (l *Loop) recoveredInfrastructureClearsWithClosed(r *store.Reader, preloadedClosed map[string]backendOutcome) ([]infraRecoveredClear, error) {
	faults, err := ReadItemFaults(r)
	if err != nil {
		return nil, err
	}
	open := preloadedClosed
	var works map[string]*pendingWork
	loaded := false
	var out []infraRecoveredClear
	for _, f := range faults {
		if f.Reason != ReasonInfrastructureRepeat || f.RunID == "" {
			continue
		}
		if f.ClearKind != "" && f.ClearKind != "none" {
			// An admitted repeat clears on its investigation item, and a later qualifying recovery
			// still clears it. A hand-linked fault stays with the item it names.
			filed, err := admissionFiledItem(r, f)
			if err != nil {
				return nil, err
			}
			if !filed {
				continue
			}
		}
		failure, err := readRecordedInfrastructureFailure(r, f.ItemID, "$.run_id", f.RunID)
		if err != nil {
			return nil, err
		}
		if failure.Backend == "" {
			continue
		}
		if !loaded {
			loaded = true
			if open == nil {
				closed, err := readInfrastructureClosedFrom(r, nil)
				if err != nil {
					return nil, err
				}
				open = closed
			}
			works, err = readPending(r)
			if err != nil {
				return nil, err
			}
		}
		if _, isClosed := open[failure.Backend]; isClosed {
			continue
		}
		afterSeq, err := runFinishSeq(r, f)
		if err != nil {
			return nil, err
		}
		recovery, ok, err := infraRecovery(r, f, failure, afterSeq)
		if err != nil || !ok {
			if err != nil {
				return nil, err
			}
			continue
		}
		w := works[f.ItemID]
		runID, laneID := autoClearEffective(f, w)
		again, err := autoClearRecorded(r, infrastructureRepeatAutoClearKind, f.ItemID, runID, laneID)
		if err != nil {
			return nil, err
		}
		if again {
			// One marked clear per effective run: a returning fault on the same run stays held.
			continue
		}
		out = append(out, infraRecoveredClear{Fault: f, Failure: failure, Recovery: recovery, Work: w})
	}
	return out, nil
}

// admissionFiledItem reports whether f clears on an investigation item that admission filed or
// joined: the item carries a drain-hold: or drain-self-fault: deduplication key.
func admissionFiledItem(r *store.Reader, f ItemFault) (bool, error) {
	if f.ClearKind != "item" || f.ClearItem == "" {
		return false, nil
	}
	var n int
	err := r.QueryRow(`SELECT COUNT(*) FROM request_words WHERE item_id=? AND (dedup_key LIKE 'drain-hold:%' OR dedup_key LIKE 'drain-self-fault:%')`, f.ClearItem).Scan(&n)
	return n > 0, err
}

// runFinishSeq is the sequence of the failing run's run.finish event, or the fault's own sequence
// when that event is missing. A probe ending after this point is evidence about the failure.
func runFinishSeq(r *store.Reader, f ItemFault) (int64, error) {
	var seq int64
	err := r.QueryRow(`SELECT seq FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, run.FinishKind, f.RunID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return f.Seq, nil
	}
	if err != nil {
		return 0, err
	}
	return seq, nil
}

// infraRecovery returns the newest qualifying recovery evidence on the failure's backend.
func infraRecovery(r *store.Reader, f ItemFault, failure infrastructureFailure, afterSeq int64) (infraRecoveryEvidence, bool, error) {
	returning, prior, err := infraPriorClears(r, f, failure, afterSeq)
	if err != nil {
		return infraRecoveryEvidence{}, false, err
	}
	// Read the passing probes before judging them: the judgement runs its own queries.
	type probeRow struct {
		seq int64
		p   policy.BackendProbePayload
	}
	var probeRows []probeRow
	probes, err := r.Query(`SELECT seq, payload FROM events WHERE kind=? AND object_id=? AND seq>? AND json_extract(payload,'$.success')=1 ORDER BY seq DESC`,
		backendProbeKind, failure.Backend, afterSeq)
	if err != nil {
		return infraRecoveryEvidence{}, false, err
	}
	for probes.Next() {
		var seq int64
		var raw []byte
		if err := probes.Scan(&seq, &raw); err != nil {
			probes.Close()
			return infraRecoveryEvidence{}, false, err
		}
		var p policy.BackendProbePayload
		if err := json.Unmarshal(raw, &p); err != nil {
			probes.Close()
			return infraRecoveryEvidence{}, false, err
		}
		probeRows = append(probeRows, probeRow{seq: seq, p: p})
	}
	err = probes.Err()
	probes.Close()
	if err != nil {
		return infraRecoveryEvidence{}, false, err
	}
	for _, row := range probeRows {
		// A stale probe started for an earlier closure cannot clear a newer fault.
		if row.p.ClosingOutcomeSeq != 0 && row.p.ClosingOutcomeSeq < afterSeq && row.seq <= f.Seq {
			continue
		}
		ev := infraRecoveryEvidence{Kind: "backend-probe", Seq: row.seq, Probe: row.p}
		ok, err := infraRecoveryQualifies(r, ev, f, failure, returning, prior)
		if err != nil {
			return infraRecoveryEvidence{}, false, err
		}
		if ok {
			return ev, true, nil
		}
	}
	if returning {
		// A returning fault clears only on a probe with changed inputs or an explicit manual probe.
		return infraRecoveryEvidence{}, false, nil
	}
	outcomes, err := r.Query(`SELECT seq, payload FROM events WHERE kind=? AND object_id=? AND seq>? AND json_extract(payload,'$.closes')=0 ORDER BY seq DESC`,
		backendOutcomeKind, failure.Backend, afterSeq)
	if err != nil {
		return infraRecoveryEvidence{}, false, err
	}
	for outcomes.Next() {
		var seq int64
		var raw []byte
		if err := outcomes.Scan(&seq, &raw); err != nil {
			outcomes.Close()
			return infraRecoveryEvidence{}, false, err
		}
		var o struct {
			TerminalSeq int64               `json:"terminal_seq"`
			Class       policy.AttemptClass `json:"class"`
		}
		if err := json.Unmarshal(raw, &o); err != nil {
			outcomes.Close()
			return infraRecoveryEvidence{}, false, err
		}
		if o.Class == policy.AttemptInfrastructure || o.Class == policy.AttemptInterrupted {
			continue
		}
		if o.TerminalSeq != 0 && o.TerminalSeq <= afterSeq {
			continue
		}
		outcomes.Close()
		return infraRecoveryEvidence{Kind: "backend-outcome", Seq: seq}, true, nil
	}
	err = outcomes.Err()
	outcomes.Close()
	if err != nil {
		return infraRecoveryEvidence{}, false, err
	}
	// Classify unsaved run.finish events on the same snapshot so recovery agrees with
	// ReadInfrastructureClosedFrom when a clean finish arrives after RecordBackendOutcomes.
	if seq, ok, err := unsavedInfraRecoverySeq(r, failure.Backend, afterSeq); err != nil || ok {
		if err != nil {
			return infraRecoveryEvidence{}, false, err
		}
		return infraRecoveryEvidence{Kind: "backend-outcome", Seq: seq}, true, nil
	}
	return infraRecoveryEvidence{}, false, nil
}

func maxSavedBackendOutcomeSeq(r *store.Reader) (int64, error) {
	var maxSavedSeq int64
	if err := r.QueryRow(`SELECT COALESCE(MAX(terminal_seq), 0) FROM backend_outcomes`).Scan(&maxSavedSeq); err != nil {
		if strings.Contains(err.Error(), "no such table: backend_outcomes") {
			return 0, nil
		}
		return 0, err
	}
	return maxSavedSeq, nil
}

// unsavedInfraRecoverySeq classifies unsaved run.finish events after max(maxSavedSeq, afterSeq)
// using the same rules as ReadInfrastructureClosedFrom and returns the newest qualifying
// non-infrastructure, non-interrupted, non-closing finish sequence on backend.
func unsavedInfraRecoverySeq(r *store.Reader, backend string, afterSeq int64) (int64, bool, error) {
	maxSavedSeq, err := maxSavedBackendOutcomeSeq(r)
	if err != nil {
		return 0, false, err
	}
	queryAfter := maxSavedSeq
	if afterSeq > queryAfter {
		queryAfter = afterSeq
	}
	unsaved, unsavedCount, err := policy.QueryBackendOutcomes(r, queryAfter)
	if err != nil || unsavedCount == 0 {
		return 0, false, err
	}
	hasBackend := false
	for _, o := range unsaved {
		if !o.Saved && o.Rec.Backend == backend {
			hasBackend = true
			break
		}
	}
	if !hasBackend {
		return 0, false, nil
	}
	offeredList, err := policy.QueryOfferedSeqs(r, queryAfter)
	if err != nil {
		return 0, false, err
	}
	offered := make(map[int64]bool, len(offeredList))
	for _, seq := range offeredList {
		offered[seq] = true
	}
	if err := internalplanner.ClassifyUnsavedBackendOutcomes(r, unsaved, offered, nil); err != nil {
		return 0, false, err
	}
	for _, o := range unsaved {
		if o.Saved || o.Rec.Backend != backend || o.Seq <= afterSeq {
			continue
		}
		if o.Closes || o.Class == policy.AttemptInfrastructure || o.Class == policy.AttemptInterrupted {
			continue
		}
		return o.Seq, true, nil
	}
	return 0, false, nil
}

// infraPriorClears reports whether an earlier matching automatic clear exists for this fault's
// identity, and returns those clears so their digests can be refused. Only clears after the latest
// non-drain clear, landed/resolved-elsewhere repair clear, or intervening non-infrastructure run
// for this item on this backend count, so an operator clear, a landed fix, or real item progress
// resets the guard while cancelled investigations and back-to-back repeats stay guarded.
func infraPriorClears(r *store.Reader, f ItemFault, failure infrastructureFailure, afterSeq int64) (bool, []infraClearedFact, error) {
	rows, err := r.Query(`SELECT seq, payload FROM events WHERE kind=? AND object_type='item' AND object_id=? ORDER BY seq`, itemFaultClearedKind, f.ItemID)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()
	var all []infraClearedFact
	boundary := int64(0)
	for rows.Next() {
		var seq int64
		var raw []byte
		if err := rows.Scan(&seq, &raw); err != nil {
			return false, nil, err
		}
		var p struct {
			Reason           string `json:"reason"`
			By               string `json:"by"`
			AutoClear        string `json:"auto_clear"`
			BlockerItem      string `json:"blocker_item"`
			Resolution       string `json:"resolution"`
			Backend          string `json:"backend"`
			Node             string `json:"node"`
			Cause            string `json:"cause"`
			Words            string `json:"words"`
			InputsDigest     string `json:"inputs_digest"`
			SessionCollision bool   `json:"session_collision"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return false, nil, err
		}
		if p.Reason == ReasonInfrastructureRepeat &&
			(p.By != "drain" || (p.BlockerItem != "" && (p.Resolution == "landed" || p.Resolution == "resolved-elsewhere"))) {
			boundary = seq
		}
		all = append(all, infraClearedFact{Seq: seq, By: p.By, AutoClear: p.AutoClear, Backend: p.Backend, Node: p.Node,
			Cause: p.Cause, Words: p.Words, InputsDigest: p.InputsDigest, SessionCollision: p.SessionCollision})
	}
	if err := rows.Err(); err != nil {
		return false, nil, err
	}
	interveningSeq, err := latestItemBackendNonInfraSeq(r, f.ItemID, failure.Backend, afterSeq)
	if err != nil {
		return false, nil, err
	}
	if interveningSeq > boundary {
		boundary = interveningSeq
	}
	var prior []infraClearedFact
	for _, c := range all {
		if c.Seq <= boundary || c.AutoClear != infrastructureRepeatAutoClearKind {
			continue
		}
		if c.Backend != failure.Backend || c.Node != failure.Node || c.Cause != failure.Cause {
			continue
		}
		if failure.Collision {
			if !c.SessionCollision {
				continue
			}
		} else if c.Words != failure.Words {
			continue
		}
		prior = append(prior, c)
	}
	return len(prior) > 0, prior, nil
}

// latestItemBackendNonInfraSeq returns the sequence of the newest non-infrastructure,
// non-interrupted run.finish for itemID on backend strictly before beforeSeq.
func latestItemBackendNonInfraSeq(r *store.Reader, itemID, backend string, beforeSeq int64) (int64, error) {
	if itemID == "" || backend == "" || beforeSeq <= 0 {
		return 0, nil
	}
	var seq int64
	err := r.QueryRow(`SELECT COALESCE(MAX(e.seq), 0)
 FROM events e
 JOIN backend_outcomes o ON o.terminal_seq = e.seq
 WHERE e.kind = ? AND e.seq < ?
   AND o.closes = 0 AND o.class NOT IN (?, ?)
   AND json_extract(e.payload, '$.item_id') = ?
   AND json_extract(e.payload, '$.backend') = ?`,
		run.FinishKind, beforeSeq, policy.AttemptInfrastructure, policy.AttemptInterrupted, itemID, backend).Scan(&seq)
	if err != nil && !strings.Contains(err.Error(), "no such table: backend_outcomes") {
		return 0, err
	}
	maxSavedSeq, err := maxSavedBackendOutcomeSeq(r)
	if err != nil || maxSavedSeq >= beforeSeq-1 {
		return seq, err
	}
	unsaved, unsavedCount, err := policy.QueryBackendOutcomes(r, maxSavedSeq)
	if err != nil || unsavedCount == 0 {
		return seq, err
	}
	hasMatch := false
	for _, o := range unsaved {
		if !o.Saved && o.Seq < beforeSeq && o.Rec.ItemID == itemID && o.Rec.Backend == backend {
			hasMatch = true
			break
		}
	}
	if !hasMatch {
		return seq, nil
	}
	offeredList, err := policy.QueryOfferedSeqs(r, maxSavedSeq)
	if err != nil {
		return 0, err
	}
	offered := make(map[int64]bool, len(offeredList))
	for _, s := range offeredList {
		offered[s] = true
	}
	if err := internalplanner.ClassifyUnsavedBackendOutcomes(r, unsaved, offered, nil); err != nil {
		return 0, err
	}
	for _, o := range unsaved {
		if o.Saved || o.Seq >= beforeSeq || o.Rec.ItemID != itemID || o.Rec.Backend != backend {
			continue
		}
		if o.Closes || o.Class == policy.AttemptInfrastructure || o.Class == policy.AttemptInterrupted {
			continue
		}
		if o.Seq > seq {
			seq = o.Seq
		}
	}
	return seq, nil
}

// infraRecoveryQualifies applies the D-OD21 guards to one passing probe. A changed-inputs probe is an
// input-change probe with a digest, or a loop-change probe whose digest no earlier probe of the same
// closure carries. A manual probe names a non-drain actor and trigger "manual".
func infraRecoveryQualifies(r *store.Reader, ev infraRecoveryEvidence, f ItemFault, failure infrastructureFailure, returning bool, prior []infraClearedFact) (bool, error) {
	p := ev.Probe
	manual := p.Trigger == "manual" && p.Actor != "" && p.Actor != policy.ProbeActorDrain
	changed := false
	if p.InputsDigest != "" {
		switch p.Trigger {
		case policy.ProbeTriggerInputChange:
			changed = true
		case policy.ProbeTriggerLoopChange:
			var seen int64
			if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND seq<? AND json_extract(payload,'$.closing_outcome_seq')=? AND json_extract(payload,'$.inputs_digest')=?`,
				backendProbeKind, failure.Backend, ev.Seq, p.ClosingOutcomeSeq, p.InputsDigest).Scan(&seen); err != nil {
				return false, err
			}
			changed = seen == 0
		}
	}
	if returning {
		for _, c := range prior {
			if changed && c.InputsDigest == p.InputsDigest {
				return false, nil
			}
		}
		return changed || manual, nil
	}
	if strings.HasPrefix(f.Detail, "adapter fault: ") || strings.HasPrefix(f.Detail, "session-id collision persisted after a fresh UUID: ") {
		return changed || manual, nil
	}
	return true, nil
}
