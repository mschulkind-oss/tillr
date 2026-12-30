package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
	"github.com/mschulkind-oss/tillr-gate/gate"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/claude"
	"github.com/mschulkind-oss/tillr-run/extract"
	"github.com/mschulkind-oss/tillr-run/pihelper"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const (
	landingOfferFile   = "landing-offer.json"
	landingAnswerFile  = "landing-answer.json"
	landingSettledFile = claude.LandingSettledFile
	callOffered        = "call.offered"
	callAnswered       = "call.answered"
	callLanded         = "call.landed"
	callDelivered      = "call.delivered"
	callClosed         = "call.closed"
)

type landingOfferObstacle struct {
	Kind   string            `json:"kind"`
	Fields map[string]string `json:"fields"`
}

type landingOfferFinding struct {
	Cause       string `json:"cause"`
	Evidence    string `json:"evidence"`
	WhyNoChange string `json:"why_no_change"`
}

type landingOffer struct {
	CallID      string                      `json:"call_id"`
	Tool        string                      `json:"tool,omitempty"`
	Commit      string                      `json:"commit,omitempty"`
	Base        string                      `json:"base"`
	Obstacle    *landingOfferObstacle       `json:"obstacle,omitempty"`
	Finding     *landingOfferFinding        `json:"finding,omitempty"`
	LeftUndone  []item.LeftUndoneEntryInput `json:"left_undone,omitempty"`
	OutsideWork []item.OutsideWorkEntry     `json:"outside_work,omitempty"`
	SurfaceWork *item.OutsideWorkEntry      `json:"surface_work,omitempty"`
	FlakeClaims []FlakeClaimEntry           `json:"flake_claims,omitempty"`
	Transcript  string                      `json:"transcript,omitempty"`
}

func (o landingOffer) toolName() string {
	switch o.Tool {
	case "obstacle":
		return "obstacle"
	case "no_change":
		return "no_change"
	case "surface_work":
		return "surface_work"
	default:
		return "land"
	}
}

func (o landingOffer) equalOffer(other landingOffer) bool {
	if o.CallID != other.CallID || o.toolName() != other.toolName() || o.Commit != other.Commit || o.Base != other.Base || o.Transcript != other.Transcript {
		return false
	}
	return reflect.DeepEqual(o.Obstacle, other.Obstacle) &&
		reflect.DeepEqual(o.Finding, other.Finding) &&
		reflect.DeepEqual(o.LeftUndone, other.LeftUndone) &&
		reflect.DeepEqual(o.OutsideWork, other.OutsideWork) &&
		reflect.DeepEqual(o.SurfaceWork, other.SurfaceWork) &&
		reflect.DeepEqual(o.FlakeClaims, other.FlakeClaims)
}

type landingOfferBaseIssue struct {
	Reason      string `json:"reason"`
	OfferedBase string `json:"offered_base"`
	StagedBase  string `json:"staged_base"`
}

type landingCall struct {
	landingOffer
	BaseIssue   *landingOfferBaseIssue `json:"base_issue,omitempty"`
	ItemID      string                 `json:"item_id"`
	RunID       string                 `json:"run_id"`
	TerminalSeq int64                  `json:"terminal_seq"`
	NodeID      string                 `json:"node_id,omitempty"`
	SessionID   string                 `json:"session_id"`
	RunLog      string                 `json:"run_log"`
	Worktree    string                 `json:"worktree"`
	Scratch     string                 `json:"scratch"`
	Adapter     string                 `json:"adapter"`
	Capability  string                 `json:"ending_capability"`
	Tool        string                 `json:"tool"`
}

// recordedOffer restores Tool from landingCall.Tool, which shadows the embedded
// landingOffer.Tool during JSON unmarshaling.
func (c landingCall) recordedOffer() landingOffer {
	o := c.landingOffer
	if o.Tool == "" {
		o.Tool = c.Tool
	}
	return o
}

type landingFinding struct {
	CriterionID string `json:"criterion_id"`
	Scope       string `json:"scope"`
}

type landingAnswer struct {
	CallID        string           `json:"call_id"`
	Kind          string           `json:"kind"`
	Stage         string           `json:"stage,omitempty"`
	Text          string           `json:"text"`
	Evidence      []string         `json:"evidence,omitempty"`
	Findings      []landingFinding `json:"findings,omitempty"`
	CheckFailures []EndingCheck    `json:"check_failures,omitempty"`
	CheckBaseSHA  string           `json:"check_base_sha,omitempty"`
	CheckHeadSHA  string           `json:"check_head_sha,omitempty"`
	// ConflictPaths and TrunkBefore describe a conflict answer: the CONFLICT lines
	// and the trunk commit the candidate must be reconciled with.
	ConflictPaths []string `json:"conflict_paths,omitempty"`
	TrunkBefore   string   `json:"trunk_before,omitempty"`
	// Surface-work response fields when Kind == "surfaced".
	Mode           string `json:"mode,omitempty"`
	Disposition    string `json:"disposition,omitempty"`
	TargetItemID   string `json:"target_item_id,omitempty"`
	FollowupLinkID string `json:"followup_link_id,omitempty"`
	MatchedBy      string `json:"matched_by,omitempty"`
}

// The event stream is the call record. The existence check and append share the
// store's writer transaction, so replay cannot insert a second offer or answer.
func appendLandingCallEvent(tx *store.Tx, kind, id string, payload any, at time.Time) error {
	seen, err := judgmentSeen(tx, kind, "call", id)
	if err != nil {
		return err
	}
	if seen != 0 {
		if kind == callOffered {
			return nil
		}
		return fmt.Errorf("call %q already has a %s event", id, kind)
	}
	if kind != callOffered {
		offered, err := judgmentSeen(tx, callOffered, "call", id)
		if err != nil {
			return err
		}
		if offered != 1 {
			return fmt.Errorf("call %q has no offer", id)
		}
	}
	switch kind {
	case callAnswered, callLanded, callDelivered:
		closed, err := judgmentSeen(tx, callClosed, "call", id)
		if err != nil {
			return err
		}
		if closed != 0 {
			return fmt.Errorf("call %q is closed", id)
		}
	}
	if kind == callDelivered || kind == callClosed {
		answered, err := judgmentSeen(tx, callAnswered, "call", id)
		if err != nil {
			return err
		}
		if (kind == callDelivered) != (answered == 1) {
			return fmt.Errorf("call %q cannot record %s in its current state", id, kind)
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: kind, ObjectType: "call", ObjectID: &id, Payload: body, At: at})
	return err
}

type landingOfferIntake int

const (
	landingOfferAbsent landingOfferIntake = iota
	landingOfferSubmitted
	landingOfferDuplicate
	landingOfferSettled
	landingOfferMissingCommit
)

func (l *Loop) noChangeLandingOfferPending(lane, runID string) bool {
	paths := []string{
		filepath.Join(run.DurableDir(l.laneDirPath(lane), runID), landingOfferFile),
		filepath.Join(RunDir(l.cfg.Root, runID), landingOfferFile),
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var offer landingOffer
		if json.Unmarshal(raw, &offer) == nil && offer.toolName() == "no_change" {
			return true
		}
	}
	return false
}

func (l *Loop) pendingBlockingLandingOffer(lane, runID string) bool {
	if l.noChangeLandingOfferPending(lane, runID) {
		return false
	}
	capability, err := stagedEndingCapability(RunDir(l.cfg.Root, runID))
	if err != nil || capability != run.EndingCallBlocks {
		return false
	}
	return claude.IsBlockingCallPending(run.DurableDir(l.laneDirPath(lane), runID))
}

func (l *Loop) processCheckRunIDs(lane string, runIDs []string) []string {
	eligible := runIDs[:0]
	for _, runID := range runIDs {
		if !l.pendingBlockingLandingOffer(lane, runID) {
			eligible = append(eligible, runID)
		}
	}
	return eligible
}

func (l *Loop) intakeLandingOffer(ctx context.Context, d Decision, rec run.Record, mainSHA string) (landingOfferIntake, error) {
	if len(d.RunRequest.Command) == 0 || d.RunRequest.Backend == "command" || evaluatorNode(d) {
		return landingOfferAbsent, nil
	}
	laneDir := l.laneDirPath(d.LaneID)
	path := filepath.Join(run.DurableDir(laneDir, rec.RunID), landingOfferFile)
	// Stat only checks presence; do not read an offer while a marked child can write it.
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			runPath := filepath.Join(RunDir(l.cfg.Root, rec.RunID), landingOfferFile)
			if _, rErr := os.Stat(runPath); rErr == nil {
				path = runPath
			} else if os.IsNotExist(rErr) {
				return landingOfferAbsent, nil
			} else {
				return landingOfferAbsent, rErr
			}
		} else {
			return landingOfferAbsent, err
		}
	}
	capability, capabilityErr := stagedEndingCapability(RunDir(l.cfg.Root, rec.RunID))
	if capabilityErr != nil {
		return landingOfferAbsent, capabilityErr
	}
	if capability != run.EndingCallBlocks {
		procs, err := awaitSurvivingRunProcesses(ctx, l.cfg.Store, rec.RunID)
		if err != nil {
			return landingOfferAbsent, err
		}
		if len(procs) > 0 {
			return landingOfferAbsent, &survivingProcessesError{RunID: rec.RunID, Step: "read landing offer", Processes: procs}
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return landingOfferAbsent, err
	}
	var offer landingOffer
	if err := json.Unmarshal(raw, &offer); err != nil {
		return landingOfferAbsent, fmt.Errorf("reading landing offer: %w", err)
	}
	if strings.TrimSpace(offer.CallID) == "" || offer.Base == "" {
		if offer.toolName() == "land" {
			// An incomplete landing offer is a no-op refusal the lane retries, not a settle fault.
			return landingOfferMissingCommit, nil
		}
		return landingOfferAbsent, Externalf("landing offer for %s is missing its call id or base", rec.RunID)
	}
	switch offer.toolName() {
	case "obstacle":
		if offer.Obstacle == nil || strings.TrimSpace(offer.Obstacle.Kind) == "" {
			return landingOfferAbsent, Externalf("obstacle call for %s is missing its obstacle kind", rec.RunID)
		}
	case "no_change":
		if offer.Commit != "" {
			return landingOfferAbsent, Externalf("no_change call for %s must not name a commit", rec.RunID)
		}
		if offer.Finding == nil || strings.TrimSpace(offer.Finding.Cause) == "" || strings.TrimSpace(offer.Finding.Evidence) == "" || strings.TrimSpace(offer.Finding.WhyNoChange) == "" {
			return landingOfferAbsent, Externalf("no_change call for %s is missing required finding fields", rec.RunID)
		}
	case "surface_work":
		if offer.Commit != "" {
			return landingOfferAbsent, Externalf("surface_work call for %s must not name a commit", rec.RunID)
		}
		if offer.SurfaceWork == nil || strings.TrimSpace(offer.SurfaceWork.Title) == "" {
			return landingOfferAbsent, Externalf("surface_work call for %s is missing its surface_work payload", rec.RunID)
		}
	default:
		if strings.TrimSpace(offer.Commit) == "" {
			return landingOfferMissingCommit, nil
		}
	}
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return landingOfferAbsent, err
	}
	defer db.Close()
	// The validation reads the lane's HEAD and its session file: I/O, so it runs here,
	// with no write open. Its inputs are all in hand, and the write below uses its answer
	// only where it used to call it.
	validated, validateErr := l.validateLandingOffer(ctx, d, rec, mainSHA, offer)
	if validateErr == nil && validated.Commit != "" {
		if err := l.pinLane(ctx, d.LaneID, d.ItemID, rec.RunID, validated.Commit); err != nil {
			return landingOfferAbsent, err
		}
	}
	var intake landingOfferIntake
	err = db.WriteTx(ctx, func(tx *store.Tx) error {
		intake = landingOfferAbsent
		var raw []byte
		err := tx.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='call' AND object_id=?`, callOffered, offer.CallID).Scan(&raw)
		if err == nil {
			var existing landingCall
			if err := json.Unmarshal(raw, &existing); err != nil {
				return err
			}
			if existing.RunID != rec.RunID {
				intake = landingOfferDuplicate
				return nil
			}
			if !existing.recordedOffer().equalOffer(offer) {
				return Externalf("run %s changed its recorded landing offer %s", rec.RunID, offer.CallID)
			}
			intake = landingOfferSubmitted
			var settled int
			if err := tx.QueryRow(`SELECT count(*) FROM events WHERE (object_type='call' AND object_id=? AND kind IN (?,?,?)) OR (object_type='run' AND object_id=? AND kind=?)`, offer.CallID, callAnswered, callClosed, callLanded, rec.RunID, examinationDoneKind).Scan(&settled); err != nil {
				return err
			}
			if settled > 0 {
				intake = landingOfferSettled
				return nil
			}
			// An unfinished replay still submits the recorded commit. Never judge a
			// new lane head or base under an earlier call's immutable offer. A lane
			// whose HEAD or base moved since the offer (a rebase, a restart) no longer
			// names a new HEAD on its staged base: that is the same no-op refusal the
			// lane retries, not a settle fault that holds the item for good.
			var replayMismatch *landingOfferMismatchError
			if errors.As(validateErr, &replayMismatch) || staleBaseRefusal(validateErr) {
				intake = landingOfferMissingCommit
				return nil
			}
			return validateErr
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var mismatch *landingOfferMismatchError
		if errors.As(validateErr, &mismatch) || staleBaseRefusal(validateErr) {
			// A landing offer that names no new HEAD on its staged base, or whose
			// rebased base is stale, is a no-op refusal the lane retries, not a settle fault.
			intake = landingOfferMissingCommit
			return nil
		}
		if validateErr != nil {
			return validateErr
		}
		intake = landingOfferSubmitted
		return appendLandingCallEvent(tx, callOffered, offer.CallID, validated, l.cfg.Now().UTC())
	})
	var noChangeMismatch *noChangeWorktreeMismatchError
	if errors.As(err, &noChangeMismatch) {
		// An upgrade may retry an infrastructure fault, but it cannot reconcile a
		// different checkout with this offer. Leave the offer and worktree intact.
		return landingOfferAbsent, l.candidateFault(ctx, Candidate{
			ItemID: d.ItemID, LaneID: d.LaneID, RunID: rec.RunID, HeadSHA: noChangeMismatch.head,
		}, noChangeMismatch.Error())
	}
	return intake, err
}

// staleBaseRefusal reports whether err is the lane refusal that a run's stale
// rebased-base receipt raises: the run must be retried from the current trunk.
func staleBaseRefusal(err error) bool {
	refusal := asLaneRefusal(err)
	return refusal != nil && refusal.Reason == ReasonStaleBase
}

// landingOfferMismatchError reports a landing offer whose commit and base are not a
// new HEAD on the staged base.
type landingOfferMismatchError struct{ RunID string }

func (e *landingOfferMismatchError) Error() string {
	return fmt.Sprintf("landing offer for %s does not name a call, its staged base, and new HEAD", e.RunID)
}

type noChangeWorktreeMismatchError struct {
	head, detail string
}

func (e *noChangeWorktreeMismatchError) Error() string { return e.detail }

func (l *Loop) validateLandingOffer(ctx context.Context, d Decision, rec run.Record, mainSHA string, offer landingOffer) (landingCall, error) {
	laneDir := l.laneDirPath(d.LaneID)
	target := l.laneTarget(d.LaneID)
	head, err := l.revParse(ctx, target, "HEAD")
	if err != nil {
		return landingCall{}, err
	}
	landingWorkingDir := ""
	if d.RunRequest != nil {
		landingWorkingDir = d.RunRequest.WorkingDir
	}
	var baseIssue *landingOfferBaseIssue
	offeredHead := head
	stagedBases := []string{l.laneFile(d.LaneID, BaseSHAFile), l.laneFile(d.LaneID, ItemBaseSHAFile)}
	from, settleErr := l.settleRebasedBaseReceipt(ctx, d.LaneID, d.ItemID, rec.RunID, mainSHA, l.cfg.Now().UTC(), false, landingWorkingDir)
	if settleErr == nil && from == offeredHead {
		// The settlement replayed the lane past a landed sibling commit, so the offer names
		// the head and base the lane had before it.
		if head, err = l.revParse(ctx, target, "HEAD"); err != nil {
			return landingCall{}, err
		}
	}
	replayed := head != offeredHead
	settledBase := l.settleBase(d.LaneID, mainSHA)
	base := l.laneFile(d.LaneID, BaseSHAFile)
	if base == "" {
		base = settledBase
		if d.Workflow != nil && d.NodeBaseSHA != "" {
			base = d.NodeBaseSHA
		}
	}
	if settleErr != nil {
		if offer.toolName() != "obstacle" || !staleBaseRefusal(settleErr) {
			return landingCall{}, settleErr
		}
		baseIssue = &landingOfferBaseIssue{Reason: settleErr.Error(), OfferedBase: offer.Base, StagedBase: base}
	}
	// A writer staged against the whole item can offer a kept candidate even
	// when it has not moved HEAD past its node's own start.
	writerNode := d.Workflow == nil
	if d.Workflow != nil {
		node := d.Workflow.Stages[d.NodeIndex]
		writerNode = node.Kind == "agent" && node.Access == "write"
	}
	wholeItemWriter := d.Workflow != nil && base == settledBase && writerNode
	itemBaseFallback := writerNode && head == base && settledBase != "" && head != settledBase && offer.Base == settledBase
	switch offer.toolName() {
	case "obstacle":
		obs := obstacleFromOffer(offer.Obstacle)
		if obs.Problem != "" {
			return landingCall{}, Externalf("obstacle call for %s is incomplete: %s", rec.RunID, obs.Problem)
		}
		if offer.Base != base && baseIssue == nil {
			baseIssue = &landingOfferBaseIssue{
				Reason:      "obstacle offer base does not match its staged base",
				OfferedBase: offer.Base,
				StagedBase:  base,
			}
		}
	case "no_change":
		// Keep a disallowed no_change offer intact until settlement, where it is a
		// worker RefusalNoOp rather than a machinery fault. The brief and decision
		// capability still control whether no_change is advertised or accepted as a
		// completion finding.
		if offer.Commit != "" {
			return landingCall{}, Externalf("no_change call for %s must not name a commit", rec.RunID)
		}
		if offer.Finding == nil || strings.TrimSpace(offer.Finding.Cause) == "" || strings.TrimSpace(offer.Finding.Evidence) == "" || strings.TrimSpace(offer.Finding.WhyNoChange) == "" {
			return landingCall{}, Externalf("no_change call for %s is missing required finding fields", rec.RunID)
		}
		// Rebase settlement updates both pins after it verifies the receipt. An
		// offer and HEAD that agree cannot by themselves replace the run's pin.
		runBase, err := os.ReadFile(filepath.Join(RunDir(l.cfg.Root, rec.RunID), BaseSHAFile))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return landingCall{}, err
		}
		stagedBase := strings.TrimSpace(string(runBase))
		if stagedBase == "" {
			stagedBase = base
		}
		if offer.Base != stagedBase || base != stagedBase || head != stagedBase {
			return landingCall{}, &noChangeWorktreeMismatchError{head: head, detail: fmt.Sprintf(
				"no_change call %q for run %s offered base %s; staged base %s, lane base %s, HEAD %s in %s. The whale must reconcile the original offer and worktree before clearing this hold.",
				offer.CallID, rec.RunID, offer.Base, stagedBase, base, head, target)}
		}
		dirty, err := l.git(ctx, target, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return landingCall{}, err
		}
		if strings.TrimSpace(dirty) != "" {
			return landingCall{}, &noChangeWorktreeMismatchError{head: head, detail: fmt.Sprintf(
				"no_change call %q for run %s requires a clean worktree at %s; %s has uncommitted changes. The whale must inspect and preserve the edits before clearing this hold.",
				offer.CallID, rec.RunID, stagedBase, target)}
		}
	case "surface_work":
		if offer.Commit != "" {
			return landingCall{}, Externalf("surface_work call for %s must not name a commit", rec.RunID)
		}
		if offer.Base != base {
			return landingCall{}, Externalf("surface_work call for %s does not match its staged base", rec.RunID)
		}
	default:
		validBase := offer.Base == base && head != base
		if itemBaseFallback {
			validBase = true
		}
		offerHead := head
		if replayed {
			offerHead = offeredHead
			validBase = slices.Contains(stagedBases, offer.Base) && head != base
		}
		if offer.Commit != offerHead || !validBase || head == settledBase ||
			(d.Workflow != nil && d.NodeBaseSHA != "" && head == d.NodeBaseSHA && !wholeItemWriter && !itemBaseFallback) {
			return landingCall{}, &landingOfferMismatchError{RunID: rec.RunID}
		}
	}
	artifactDir := laneDir
	if d.RunRequest.ReadOnlyGroup != "" {
		artifactDir = run.NodeDir(laneDir, rec.RunID)
	}
	session, err := landingOfferSession(l.cfg.Root, rec.RunID, artifactDir)
	if err != nil {
		return landingCall{}, err
	}
	if session == "" {
		return landingCall{}, Externalf("landing offer for %s has no staged session", rec.RunID)
	}
	adapter := d.RunRequest.Command[0]
	capability, err := stagedEndingCapability(RunDir(l.cfg.Root, rec.RunID))
	if err != nil {
		return landingCall{}, err
	}
	call := landingCall{landingOffer: offer, BaseIssue: baseIssue, ItemID: d.RunRequest.ItemID, RunID: rec.RunID, TerminalSeq: rec.EventSeq, SessionID: session, RunLog: filepath.Join(artifactDir, rec.RunID+".log"), Worktree: target, Scratch: run.DurableDir(laneDir, rec.RunID), Adapter: adapter, Capability: capability, Tool: offer.toolName()}
	if d.Workflow != nil {
		call.NodeID = d.Workflow.Stages[d.NodeIndex].ID
	}
	return call, nil
}

func obstacleFromOffer(raw *landingOfferObstacle) Obstacle {
	if raw == nil {
		return Obstacle{Problem: "missing obstacle"}
	}
	fields := make(map[string]string, len(raw.Fields))
	for k, v := range raw.Fields {
		fields[strings.ToUpper(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	o := Obstacle{Kind: strings.ToLower(strings.TrimSpace(raw.Kind)), Fields: fields}
	o.Problem = o.ValidateProblem()
	return o
}

func formatObstacleReport(o Obstacle) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s\n", ObstacleField, o.Kind)
	names := append(append([]string(nil), obstacleRequired[o.Kind]...), obstacleOptional[o.Kind]...)
	for _, name := range names {
		val := o.Field(name)
		if val == "" && !slices.Contains(obstacleRequired[o.Kind], name) {
			continue
		}
		if strings.Contains(val, "\n") {
			fmt.Fprintf(&b, "%s:\n%s\n", name, val)
		} else {
			fmt.Fprintf(&b, "%s: %s\n", name, val)
		}
	}
	b.WriteString(ReportFooter + " blocked\n")
	return b.String()
}

func (l *Loop) offeredObstacle(ctx context.Context, runID string) (Obstacle, bool, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return Obstacle{}, false, err
	}
	defer db.Close()
	var raw []byte
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? ORDER BY seq DESC LIMIT 1`, callOffered, runID).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Obstacle{}, false, nil
	}
	if err != nil {
		return Obstacle{}, false, err
	}
	var call landingCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return Obstacle{}, false, err
	}
	if call.Tool != "obstacle" || call.Obstacle == nil {
		return Obstacle{}, false, nil
	}
	return obstacleFromOffer(call.Obstacle), true, nil
}

func (l *Loop) offeredNoChange(ctx context.Context, runID string) (landingOfferFinding, bool, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return landingOfferFinding{}, false, err
	}
	defer db.Close()
	var raw []byte
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? ORDER BY seq DESC LIMIT 1`, callOffered, runID).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return landingOfferFinding{}, false, nil
	}
	if err != nil {
		return landingOfferFinding{}, false, err
	}
	var call landingCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return landingOfferFinding{}, false, err
	}
	if call.Tool != "no_change" || call.Finding == nil {
		return landingOfferFinding{}, false, nil
	}
	return landingOfferFinding{
		Cause:       strings.TrimSpace(call.Finding.Cause),
		Evidence:    strings.TrimSpace(call.Finding.Evidence),
		WhyNoChange: strings.TrimSpace(call.Finding.WhyNoChange),
	}, true, nil
}

func (l *Loop) offeredLeftUndone(ctx context.Context, runID string) ([]item.LeftUndoneEntryInput, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var raw []byte
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? ORDER BY seq DESC LIMIT 1`, callOffered, runID).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var call landingCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return nil, err
	}
	if call.Tool != "land" && call.Tool != "" {
		return nil, nil
	}
	return call.LeftUndone, nil
}

func (l *Loop) offeredOutsideWork(ctx context.Context, runID string) ([]item.OutsideWorkEntry, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var raw []byte
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT payload FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? AND COALESCE(json_extract(payload,'$.tool'),'') IN ('land','no_change','') ORDER BY seq DESC LIMIT 1`,
			callOffered, runID,
		).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var call landingCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return nil, err
	}
	return call.OutsideWork, nil
}

func (l *Loop) offeredFlakeClaims(ctx context.Context, runID string) ([]FlakeClaimEntry, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var raw []byte
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT payload FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? AND COALESCE(json_extract(payload,'$.tool'),'') IN ('land','') ORDER BY seq DESC LIMIT 1`,
			callOffered, runID,
		).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var call landingCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return nil, err
	}
	return call.FlakeClaims, nil
}

func (l *Loop) offeredSurfaceWork(ctx context.Context, runID string) (landingCall, bool, error) {
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return landingCall{}, false, err
	}
	defer db.Close()
	var raw []byte
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(
			`SELECT o.payload FROM events o
			 WHERE o.kind=? AND o.object_type='call' AND json_extract(o.payload,'$.run_id')=? AND json_extract(o.payload,'$.tool')='surface_work'
			   AND NOT EXISTS (SELECT 1 FROM events e WHERE e.object_type='call' AND e.object_id=o.object_id AND e.kind IN (?,?))
			 ORDER BY o.seq DESC LIMIT 1`,
			callOffered, runID, callAnswered, callClosed,
		).Scan(&raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return landingCall{}, false, nil
	}
	if err != nil {
		return landingCall{}, false, err
	}
	var call landingCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return landingCall{}, false, err
	}
	if call.Tool != "surface_work" || call.SurfaceWork == nil {
		return landingCall{}, false, nil
	}
	return call, true, nil
}

func (l *Loop) answerSurfaceWorkCall(ctx context.Context, call landingCall, ans landingAnswer) error {
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer db.Close()
	at := l.cfg.Now().UTC()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callAnswered, call.CallID, ans, at)
	})
}

func (l *Loop) closeSurfaceWorkCall(ctx context.Context, callID, reason string) error {
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer db.Close()
	at := l.cfg.Now().UTC()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		return appendLandingCallEvent(tx, callClosed, callID, landingCallClose{Reason: reason}, at)
	})
}

func (l *Loop) stageSurfaceWorkAnswer(lane, runID string, call landingCall, ans landingAnswer) error {
	dir := run.DurableDir(l.laneDirPath(lane), runID)
	if err := writeLandingArtifact(dir, landingAnswerFile, ans); err != nil {
		return err
	}
	if call.Transcript != "" {
		if err := os.WriteFile(filepath.Join(dir, "landing-transcript"), []byte(call.Transcript+"\n"), 0600); err != nil {
			return err
		}
	}
	_ = os.Remove(filepath.Join(dir, landingOfferFile))
	_ = os.Remove(filepath.Join(RunDir(l.cfg.Root, runID), landingOfferFile))
	return nil
}

func (l *Loop) settleSurfaceWorkOffer(
	ctx context.Context,
	decision Decision,
	request run.Request,
	record run.Record,
	lane, worktree, mainSHA, tick string,
	at time.Time,
	result *LoopResult,
	timing *PassTiming,
	watched []string,
	deferJudge bool,
	swCall landingCall,
) laneOutcome {
	entry := *swCall.SurfaceWork
	if entry.Mode == item.OutsideWorkModeBlock {
		settlement, err := l.settleSurfaceBlock(ctx, request.ItemID, request.RunID, entry)
		if err != nil {
			return laneOutcome{err: err}
		}
		if settlement.Refused {
			ans := landingAnswer{
				CallID: swCall.CallID,
				Kind:   "refused",
				Mode:   item.OutsideWorkModeBlock,
				Text:   settlement.RefusalDetail,
			}
			if err := l.answerSurfaceWorkCall(ctx, swCall, ans); err != nil {
				return laneOutcome{err: err}
			}
			if err := l.stageSurfaceWorkAnswer(lane, request.RunID, swCall, ans); err != nil {
				return laneOutcome{err: err}
			}
			if swCall.Capability == run.EndingCallBlocks {
				return laneOutcome{}
			}
			contReq := request
			contReq.SessionTurn = true
			resumed, resumedLog, stop, err := l.runContinuation(ctx, lane, contReq, worktree, record, tick, at, result, watched, "surface_work refused")
			if err != nil || stop != "" {
				return laneOutcome{err: err, stop: stop}
			}
			if resumed.RunID == "" {
				return laneOutcome{}
			}
			return l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
		}
		reasonTarget := settlement.TargetItemID
		if reasonTarget == "" {
			reasonTarget = settlement.Result.FollowupLinkID
		}
		saved, err := l.saveEndedItemWork(ctx, lane, request.RunID, request.ItemID, StateBlocked, "surfaced blocker "+reasonTarget)
		if err != nil {
			return laneOutcome{err: err}
		}
		if saved && settlement.Result.FollowupLinkID != "" {
			if err := l.recordOutsideWorkSavedRef(ctx, settlement.Result.FollowupLinkID, "refs/tillr/ended/"+request.RunID); err != nil {
				return laneOutcome{err: err}
			}
		}
		if err := l.closeSurfaceWorkCall(ctx, swCall.CallID, "parked-on-blocker"); err != nil {
			return laneOutcome{err: err}
		}
		if err := writeLandingSettlement(swCall); err != nil {
			return laneOutcome{err: err}
		}
		_ = os.Remove(filepath.Join(run.DurableDir(l.laneDirPath(lane), request.RunID), landingOfferFile))
		_ = os.Remove(filepath.Join(RunDir(l.cfg.Root, request.RunID), landingOfferFile))
		l.reportf("loop: %s %s\n", request.RunID, formatOutsideWorkSummary(item.OutsideWorkResult{}, 1))
		return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "parked on surfaced blocker "+reasonTarget)}
	}

	if err := l.validateOutsideWorkEntry(&entry, item.OutsideWorkModeContinue); err != nil {
		_ = l.recordOutsideWorkMalformed(ctx, request.ItemID, request.RunID, err.Error(), entry.Title)
		ans := landingAnswer{
			CallID: swCall.CallID,
			Kind:   "refused",
			Mode:   entry.Mode,
			Text:   err.Error(),
		}
		if err := l.answerSurfaceWorkCall(ctx, swCall, ans); err != nil {
			return laneOutcome{err: err}
		}
		if err := l.stageSurfaceWorkAnswer(lane, request.RunID, swCall, ans); err != nil {
			return laneOutcome{err: err}
		}
		if swCall.Capability == run.EndingCallBlocks {
			return laneOutcome{}
		}
		contReq := request
		contReq.SessionTurn = true
		resumed, resumedLog, stop, err := l.runContinuation(ctx, lane, contReq, worktree, record, tick, at, result, watched, "surface_work refused")
		if err != nil || stop != "" {
			return laneOutcome{err: err, stop: stop}
		}
		if resumed.RunID == "" {
			return laneOutcome{}
		}
		return l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
	}

	res, err := l.settleOutsideWorkContinue(ctx, request.ItemID, request.RunID, []item.OutsideWorkEntry{entry})
	if err != nil {
		return laneOutcome{err: err}
	}
	l.reportf("loop: %s %s\n", request.RunID, formatOutsideWorkSummary(res, 0))
	var r item.OutsideWorkEntryResult
	if len(res.Results) > 0 {
		r = res.Results[0]
	}
	text := fmt.Sprintf("outside-work recorded (%s): followup_link_id=%s", r.Disposition, r.FollowupLinkID)
	if r.TargetItemID != "" {
		text = fmt.Sprintf("outside-work recorded (%s): target_item_id=%s followup_link_id=%s", r.Disposition, r.TargetItemID, r.FollowupLinkID)
	}
	ans := landingAnswer{
		CallID:         swCall.CallID,
		Kind:           "surfaced",
		Mode:           item.OutsideWorkModeContinue,
		Disposition:    r.Disposition,
		TargetItemID:   r.TargetItemID,
		FollowupLinkID: r.FollowupLinkID,
		MatchedBy:      r.MatchedBy,
		Text:           text,
	}
	if err := l.answerSurfaceWorkCall(ctx, swCall, ans); err != nil {
		return laneOutcome{err: err}
	}
	if err := l.stageSurfaceWorkAnswer(lane, request.RunID, swCall, ans); err != nil {
		return laneOutcome{err: err}
	}
	if swCall.Capability == run.EndingCallBlocks {
		return laneOutcome{}
	}
	contReq := request
	contReq.SessionTurn = true
	resumed, resumedLog, stop, err := l.runContinuation(ctx, lane, contReq, worktree, record, tick, at, result, watched, "surface_work continue")
	if err != nil || stop != "" {
		return laneOutcome{err: err, stop: stop}
	}
	if resumed.RunID == "" {
		return laneOutcome{}
	}
	return l.settle(ctx, decision, resumed, resumedLog, mainSHA, tick, at, result, timing, watched, deferJudge)
}

func (l *Loop) settleOfferedOutsideWork(ctx context.Context, itemID, runID string) error {
	entries, err := l.offeredOutsideWork(ctx, runID)
	if err != nil || len(entries) == 0 {
		return err
	}
	res, err := l.settleOutsideWorkContinue(ctx, itemID, runID, entries)
	if err != nil {
		return err
	}
	l.reportf("loop: %s %s\n", runID, formatOutsideWorkSummary(res, 0))
	return nil
}

func (l *Loop) settleFooterOutsideWork(ctx context.Context, itemID, runID, log string) error {
	ow := extract.ExtractOutsideWork(log)
	if ow.Malformed != "" {
		return l.recordOutsideWorkMalformed(ctx, itemID, runID, ow.Malformed, ow.RawExcerpt)
	}
	if !ow.Found || len(ow.Entries) == 0 {
		return nil
	}
	res, err := l.settleOutsideWorkContinue(ctx, itemID, runID, outsideWorkEntriesFromExtract(ow.Entries))
	if err != nil {
		return err
	}
	l.reportf("loop: %s %s\n", runID, formatOutsideWorkSummary(res, 0))
	return nil
}

func (l *Loop) trySettleFooterSurfaceBlock(ctx context.Context, request run.Request, lane, log string) (laneOutcome, bool) {
	sb := extract.ExtractSurfaceBlock(log)
	if sb.Malformed != "" {
		_ = l.recordOutsideWorkMalformed(ctx, request.ItemID, request.RunID, sb.Malformed, sb.RawExcerpt)
		return laneOutcome{}, false
	}
	if !sb.Found || sb.Entry == nil {
		return laneOutcome{}, false
	}
	entries := outsideWorkEntriesFromExtract([]extract.OutsideWorkEntry{*sb.Entry})
	return l.settleFooterSurfaceBlock(ctx, request, lane, entries[0])
}

func (l *Loop) settleFooterSurfaceBlock(ctx context.Context, request run.Request, lane string, entry item.OutsideWorkEntry) (laneOutcome, bool) {
	settlement, err := l.settleSurfaceBlock(ctx, request.ItemID, request.RunID, entry)
	if err != nil {
		return laneOutcome{err: err}, true
	}
	if settlement.Refused {
		return laneOutcome{}, false
	}
	reasonTarget := settlement.TargetItemID
	if reasonTarget == "" {
		reasonTarget = settlement.Result.FollowupLinkID
	}
	saved, err := l.saveEndedItemWork(ctx, lane, request.RunID, request.ItemID, StateBlocked, "surfaced blocker "+reasonTarget)
	if err != nil {
		return laneOutcome{err: err}, true
	}
	if saved && settlement.Result.FollowupLinkID != "" {
		if err := l.recordOutsideWorkSavedRef(ctx, settlement.Result.FollowupLinkID, "refs/tillr/ended/"+request.RunID); err != nil {
			return laneOutcome{err: err}, true
		}
	}
	l.reportf("loop: %s %s\n", request.RunID, formatOutsideWorkSummary(item.OutsideWorkResult{}, 1))
	return laneOutcome{stop: l.abandon(ctx, lane, request.RunID, l.headOf(ctx, lane), "parked on surfaced blocker "+reasonTarget)}, true
}

const (
	endingCapabilitiesKind = "drain.ending-capabilities"
	piFeaturesKind         = "drain.pi-features"
)

const (
	defaultPiFeaturesProbeTimeout = 10 * time.Second
	defaultPiFeaturesWaitDelay    = time.Second
)

func envLookup(env []string, name string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], name+"="); ok {
			return v, true
		}
	}
	return "", false
}

func lookPathInEnv(file string, env []string) (string, error) {
	if strings.ContainsRune(file, filepath.Separator) {
		return exec.LookPath(file)
	}
	pathVal, ok := envLookup(env, "PATH")
	if !ok {
		return exec.LookPath(file)
	}
	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, file)
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		if info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
}

// Probe the executable, not its version or an adapter declaration: a rejected or
// malformed feature response means the original footer protocol remains in force.
func probePiEndingCapability(ctx context.Context, env ...string) (string, string, []string) {
	return probePiEndingCapabilityWithTiming(ctx, defaultPiFeaturesProbeTimeout, defaultPiFeaturesWaitDelay, env...)
}

func probePiEndingCapabilityWithTiming(ctx context.Context, probeTimeout, waitDelay time.Duration, env ...string) (string, string, []string) {
	path, err := lookPathInEnv("pi", env)
	if err != nil {
		return run.EndingFooter, "", nil
	}
	probe, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probe, path, "--features")
	subprocenv.WorkerIsolated(nil).WithMergeRaw(env...).Apply(cmd)
	cmd.WaitDelay = waitDelay
	out, err := cmd.Output()
	var features []string
	if err == nil && json.Unmarshal(out, &features) == nil {
		for _, feature := range features {
			if feature == "parked-tool-calls" {
				return run.EndingCallSuspends, path, features
			}
		}
		return run.EndingFooter, path, features
	}
	return run.EndingFooter, path, nil
}

const claudeDeferredMarker = "No deferred tool marker found in the resumed session"

// Probe the executable, as pi's probe does: a binary that predates deferred-tool resume, an
// absent one, or one with the feature switched off in the environment keeps the footer.
// `--continue` in an empty directory has no session to continue, so the probe starts no
// model turn; a binary that knows deferred-tool resume names its marker on standard error.
func probeClaudeEndingCapability(ctx context.Context, env ...string) (string, string) {
	return probeClaudeEndingCapabilityWithTiming(ctx, defaultPiFeaturesProbeTimeout, defaultPiFeaturesWaitDelay, env...)
}

func probeClaudeEndingCapabilityWithTiming(ctx context.Context, probeTimeout, waitDelay time.Duration, env ...string) (string, string) {
	path, err := lookPathInEnv("claude", env)
	if err != nil {
		return run.EndingFooter, ""
	}
	disabled := os.Getenv("CLAUDE_CODE_DISABLE_DEFERRED_TOOL_RESUME")
	if v, ok := envLookup(env, "CLAUDE_CODE_DISABLE_DEFERRED_TOOL_RESUME"); ok {
		disabled = v
	}
	if disabled != "" {
		return run.EndingFooter, ""
	}
	dir, err := os.MkdirTemp("", "tillr-claude-probe-")
	if err != nil {
		return run.EndingFooter, path
	}
	defer os.RemoveAll(dir)
	probe, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probe, path, "-p", "--setting-sources", "", "--continue")
	cmd.Dir = dir
	subprocenv.WorkerIsolated(nil).WithMergeRaw(env...).WithMergeRaw("YOLO_NO_LAUNCH_FLAGS=1").Apply(cmd)
	cmd.Stdin = strings.NewReader("")
	cmd.WaitDelay = waitDelay
	var stderr strings.Builder
	cmd.Stderr = &stderr
	_ = cmd.Run()
	if probe.Err() == nil && strings.Contains(stderr.String(), claudeDeferredMarker) {
		return run.EndingCallSuspends, path
	}
	return run.EndingFooter, path
}

func (l *Loop) recordEndingCapabilities(ctx context.Context) error {
	capabilities := make(map[string]string)
	var (
		probed       bool
		piCapability string
		piPath       string
		piFeatures   []string

		claudeProbed     bool
		claudeCapability string
	)
	if l.cfg.Policy == nil {
		l.endingCapabilities = capabilities
		return nil
	}
	for _, backend := range l.cfg.Policy.Backends {
		adapter, err := resolveAdapterPath(l.cfg.Root, backend.Adapter)
		if err != nil {
			return err
		}
		if _, ok := capabilities[adapter]; ok {
			continue
		}
		path := adapter
		if !filepath.IsAbs(path) {
			path = filepath.Join(l.cfg.Root, path)
		}
		capability := run.EndingFooter
		if _, err := os.Stat(filepath.Join(filepath.Dir(path), "ending-capability")); err == nil {
			capability, err = run.ReadEndingCapability("", path)
			if err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if filepath.Base(filepath.Dir(path)) == "pi" {
			if !probed {
				piCapability, piPath, piFeatures = probePiEndingCapability(ctx, l.cfg.ChildEnv...)
				probed = true
			}
			capability = piCapability
		}
		if filepath.Base(filepath.Dir(path)) == "claude" && capability == run.EndingCallSuspends {
			if !claudeProbed {
				claudeCapability, _ = probeClaudeEndingCapability(ctx, l.cfg.ChildEnv...)
				claudeProbed = true
			}
			capability = claudeCapability
		}
		capabilities[adapter] = capability
	}
	body, err := json.Marshal(capabilities)
	if err != nil {
		return err
	}
	var featuresBody []byte
	if probed {
		featuresBody, err = json.Marshal(struct {
			Path       string   `json:"path"`
			Capability string   `json:"capability"`
			Features   []string `json:"features,omitempty"`
		}{
			Path:       piPath,
			Capability: piCapability,
			Features:   piFeatures,
		})
		if err != nil {
			return err
		}
	}
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		at := l.cfg.Now().UTC()
		if _, err := tx.Append(event.Event{Kind: endingCapabilitiesKind, ObjectType: "drain", Payload: body, At: at}); err != nil {
			return err
		}
		if probed {
			if _, err := tx.Append(event.Event{Kind: piFeaturesKind, ObjectType: "drain", Payload: featuresBody, At: at}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	l.endingCapabilities = capabilities
	return nil
}

// refusalEvidence is what an answer to a refused landing call quotes from files: the gate
// plan's command for each failing check, and each check's log. It depends only on the run
// and the refusal's checks, so it is read before the write that records the answer, with
// no store write open (tools/tillr/store/ioguard.go).
type refusalEvidence struct {
	commands map[string][]string
	logs     map[string]refusalLog
}

type refusalLog struct {
	body []byte
	err  error
}

// readRefusalEvidence reads the files answerLandingRefusal quotes. A refusal with no checks
// reads nothing.
func (l *Loop) readRefusalEvidence(runID string, refusal refusalPayload) refusalEvidence {
	ev := refusalEvidence{commands: map[string][]string{}, logs: map[string]refusalLog{}}
	if len(refusal.Checks) == 0 {
		return ev
	}
	planPath := filepath.Join(RunDir(l.cfg.Root, runID), GatePlanRecord)
	if raw, err := os.ReadFile(planPath); err == nil {
		if _, plan, err := gate.DecodePlan(raw); err == nil {
			for _, check := range plan.Checks {
				ev.commands[check.CheckID] = check.Command
			}
		}
	}
	for _, check := range refusal.Checks {
		if check.LogRef == "" {
			continue
		}
		if _, seen := ev.logs[check.LogRef]; !seen {
			body, err := os.ReadFile(check.LogRef)
			ev.logs[check.LogRef] = refusalLog{body: body, err: err}
		}
	}
	return ev
}

// A judge's negative verdict returns to a parked landing call. Footer workers
// keep the ordinary judge hold; they have no call to reopen.
func (l *Loop) captureJudgeLandingSession(ctx context.Context, c Candidate) (*WorkerSession, error) {
	suspends, err := l.offeredSuspendingCall(ctx, c.RunID)
	if err != nil || !suspends {
		return nil, err
	}
	return l.captureWorkerSession(ctx, c)
}

// offeredSuspendingCall reports whether the run parked its session on a
// call-suspends landing call, which a result can later answer.
func (l *Loop) offeredSuspendingCall(ctx context.Context, runID string) (bool, error) {
	if l.cfg.Store == "" {
		return false, nil
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var suspends bool
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=? AND json_extract(payload,'$.ending_capability')=?)`, callOffered, runID, run.EndingCallSuspends).Scan(&suspends)
	})
	return suspends, err
}

// answerLandingRefusal answers the run's open landing call with the refusal, quoting ev,
// which the caller read before its write (readRefusalEvidence). It reads no file.
type landingAnswerPublication struct {
	Call          landingCall
	Answer        landingAnswer
	Refusal       boundedoutput.Plan
	PublishAnswer bool
}

func (l *Loop) answerLandingRefusal(tx *store.Tx, candidate Candidate, refusal refusalPayload, ev refusalEvidence, at time.Time) (*landingAnswerPublication, error) {
	outcome := ""
	switch refusal.Step {
	case RefusalFence:
		outcome = "fence-refused"
	case RefusalDeliveryOrder:
		outcome = RefusalDeliveryOrder
	case RefusalGate:
		outcome = "gate-refused"
	case RefusalConflict:
		outcome = "conflict"
	case RefusalReverted:
		outcome = "reverted"
	case RefusalVerifyNotDone:
		if refusal.WorkerSession != nil {
			outcome = "judge-refused"
		}
	case ReasonEvalFailed:
		outcome = "judge-refused"
	case IdenticalRepeatPrefix:
		outcome = "identical-repeat"
	case RefusalLeftUndoneInvalid:
		// A parked land(left_undone) the validator rejected is answered as a refusal the
		// worker can fix on the same call, so the offer does not stay open.
		outcome = RefusalLeftUndoneInvalid
	}
	writerID := judgeWriterRun(candidate)
	choice := chooseLandingCallAnswer(outcome)
	if choice.Kind == "" {
		if refusal.Step == RefusalNoOp || refusal.Step == RefusalPlanWrong {
			var tool string
			if err := tx.QueryRow(
				`SELECT COALESCE(json_extract(o.payload,'$.tool'),'') FROM events o
				 WHERE o.kind=? AND o.object_type='call' AND json_extract(o.payload,'$.run_id')=?
				   AND NOT EXISTS (SELECT 1 FROM events e WHERE e.object_type='call' AND e.object_id=o.object_id AND e.kind IN (?,?))
				 ORDER BY o.seq DESC LIMIT 1`,
				callOffered, writerID, callAnswered, callClosed,
			).Scan(&tool); err == nil && tool == "obstacle" {
				choice = landingCallChoice{Kind: "obstacle-answer"}
			}
		}
		if choice.Kind == "" {
			return nil, nil
		}
	}
	var raw []byte
	err := tx.QueryRow(
		`SELECT o.payload FROM events o
		 WHERE o.kind=? AND o.object_type='call' AND json_extract(o.payload,'$.run_id')=?
		   AND NOT EXISTS (SELECT 1 FROM events e WHERE e.object_type='call' AND e.object_id=o.object_id AND e.kind=?)
		 ORDER BY o.seq DESC LIMIT 1`,
		callOffered, writerID, callAnswered,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var call landingCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return nil, err
	}
	closed, err := judgmentSeen(tx, callClosed, "call", call.CallID)
	if err != nil {
		return nil, err
	}
	if closed != 0 {
		return nil, nil
	}
	scratch := strings.TrimSpace(call.Scratch)
	if scratch == "" {
		if strings.TrimSpace(call.RunID) == "" {
			return nil, fmt.Errorf("landing call %q has no durable scratch directory or run id", call.CallID)
		}
		scratch = RunDir(l.cfg.Root, call.RunID)
	}
	if !filepath.IsAbs(scratch) {
		return nil, fmt.Errorf("landing call %q has non-absolute durable scratch directory %q", call.CallID, scratch)
	}
	call.Scratch = scratch
	landed, err := judgmentSeen(tx, callLanded, "call", call.CallID)
	if err != nil {
		return nil, err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "ANSWER: %s\n", choice.Kind)
	if choice.Stage != "" {
		fmt.Fprintf(&text, "Stage: %s\n", choice.Stage)
	}
	if refusal.Step == RefusalGate {
		// What failed comes first, in the gate's own words; the logs below are the supplement.
		text.WriteString(failureSummary(refusal.Checks))
	}
	if refusal.Detail != "" {
		fmt.Fprintln(&text, refusal.Detail)
	}
	if refusal.Step == RefusalConflict && refusal.TrunkBefore != "" {
		fmt.Fprintf(&text, "Trunk commit: %s\nMerge or rebase your branch onto %s, resolve the conflicting paths above, commit, and call `land` again.\n", refusal.TrunkBefore, refusal.TrunkBefore)
	}
	head := candidate.HeadSHA
	if head == "" {
		head = call.Commit
	}
	base := candidate.BaseSHA
	if base == "" {
		base = call.Base
	}
	if refusal.Step == RefusalReverted {
		// The worker's own branch is kept where it was, so its head is named apart from
		// the revert commit, which is the trunk tip the repaired commit must sit on.
		if s := refusal.WorkerSession; s != nil && s.HeadSHA != "" {
			head = s.HeadSHA
		}
		if revert := candidate.HeadSHA; revert != "" {
			fmt.Fprintf(&text, "Landed commit: %s\nRevert commit (trunk tip): %s\nRebase or merge your branch onto %s, repair the failing checks above, commit, and call `land` again.\n", refusal.RedSHA, revert, revert)
			base = revert
		}
	}
	if call.Tool == "no_change" {
		fmt.Fprintf(&text, "Offer tool: no_change\nBranch head: %s\nLast base: %s\nOffer run: %s\nOffer scratch: %s\n", head, base, call.RunID, call.Scratch)
	} else {
		fmt.Fprintf(&text, "Offer commit: %s\nBranch head: %s\nLast base: %s\nOffer run: %s\nOffer scratch: %s\n", call.Commit, head, base, call.RunID, call.Scratch)
	}
	commands := ev.commands
	answer := landingAnswer{CallID: call.CallID, Kind: choice.Kind, Stage: choice.Stage}
	if refusal.Step == RefusalGate && len(refusal.Checks) > 0 {
		answer.CheckFailures, answer.CheckBaseSHA, answer.CheckHeadSHA = refusal.Checks, refusal.BaseSHA, refusal.HeadSHA
		fmt.Fprintf(&text, "Gate base: %s\nGate candidate: %s\n", refusal.BaseSHA, refusal.HeadSHA)
		text.WriteString("Re-run each failed check by its exact ID; a different passing command does not clear it.\n")
	}
	if refusal.Step == RefusalConflict {
		answer.ConflictPaths, answer.TrunkBefore = refusal.ConflictPaths, refusal.TrunkBefore
	}
	if c := candidate.Judge; c != nil && choice.Stage == "judge" {
		var output item.JudgeOutput
		if json.Unmarshal(c.Raw, &output) == nil {
			for _, verdict := range output.Verdicts {
				if verdict.Verdict != item.VerdictNotDone {
					continue
				}
				answer.Findings = append(answer.Findings, landingFinding{CriterionID: verdict.CriterionID, Scope: "content"})
				fmt.Fprintf(&text, "Criterion %s (content): %s\n", verdict.CriterionID, strings.TrimSpace(verdict.Reason))
				answer.Evidence = append(answer.Evidence, verdict.Evidence...)
			}
			if len(answer.Findings) > 0 {
				text.WriteString("Fix the findings, run the command the verifier named, and show the output, before calling `land` again.\n")
			}
		}
	}
	for _, check := range refusal.Checks {
		fmt.Fprintf(&text, "Check: %s\n", check.CheckID)
		baseResult := check.BaseResult
		if baseResult == "" {
			baseResult = "unknown"
		}
		fmt.Fprintf(&text, "Base result: %s\n", baseResult)
		if len(check.Paths) != 0 {
			fmt.Fprintf(&text, "Coupled paths: %s\n", strings.Join(check.Paths, ", "))
		}
		if argv := commands[check.CheckID]; len(argv) > 0 {
			fmt.Fprintf(&text, "Command: %q\n", argv)
		}
		if check.LogRef == "" {
			continue
		}
		answer.Evidence = append(answer.Evidence, check.LogRef)
		read := ev.logs[check.LogRef]
		log, err := read.body, read.err
		if read.body == nil && read.err == nil {
			err = os.ErrNotExist // not read before the write: quoted by path only
		}
		switch {
		case err != nil:
			fmt.Fprintf(&text, "Full log: %s\n", check.LogRef)
		case utf8.RuneCount(log) <= 30000:
			fmt.Fprintln(&text, string(log))
		default:
			chars := []rune(string(log))
			fmt.Fprintf(&text, "%s\n[Full log: %s]\n%s\n", string(chars[:5000]), check.LogRef, string(chars[len(chars)-25000:]))
		}
	}
	logID := sanitizeLandingCallID(call.CallID)
	if logID == "" {
		return nil, fmt.Errorf("landing call %q has no usable call id for its refusal log", call.CallID)
	}
	refusalPlan, err := boundedoutput.Prepare(text.String(), filepath.Join(call.Scratch, "landing-refusal-"+logID+".log"))
	if err != nil {
		return nil, fmt.Errorf("bounding landing refusal for call %s: %w", call.CallID, err)
	}
	answer.Text = refusalPlan.Text
	if err := appendLandingCallEvent(tx, callAnswered, call.CallID, answer, at); err != nil {
		return nil, err
	}
	publication := &landingAnswerPublication{
		Call: call, Answer: answer, Refusal: refusalPlan,
		PublishAnswer: call.Capability == run.EndingCallBlocks && landed == 0,
	}
	if !publication.PublishAnswer && !refusalPlan.Truncated {
		return nil, nil
	}
	return publication, nil
}

func sanitizeLandingCallID(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, "-%x-", r)
		}
	}
	return b.String()
}

func publishLandingAnswer(publication *landingAnswerPublication) error {
	if publication == nil {
		return nil
	}
	if err := publication.Refusal.Persist(); err != nil {
		return err
	}
	if !publication.PublishAnswer {
		return nil
	}
	return writeLandingArtifact(publication.Call.Scratch, landingAnswerFile, publication.Answer)
}

type landingSettlement struct {
	CallID string `json:"call_id"`
	Text   string `json:"text"`
}

func writeLandingSettlement(call landingCall) error {
	if call.Capability != run.EndingCallBlocks {
		return nil
	}
	if strings.TrimSpace(call.CallID) == "" || strings.TrimSpace(call.Scratch) == "" {
		return Externalf("cannot settle call-blocks run %s without a call id and durable directory", call.RunID)
	}
	return writeLandingArtifact(call.Scratch, landingSettledFile, landingSettlement{
		CallID: call.CallID,
		Text:   "Landing settled.",
	})
}

// writeLandingArtifact publishes a complete record before the waiting call can consume it.
func writeLandingArtifact(dir, name string, value any) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".landing-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(value)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

type landingCallDelivery struct {
	Form  string `json:"form"`
	RunID string `json:"run_id"`
}

func (l *Loop) returnedLandingAnswer(ctx context.Context, d Decision) (landingCall, landingAnswer, error) {
	var call landingCall
	var answer landingAnswer
	if d.Returned == nil || d.Returned.RunID == "" {
		return call, answer, nil
	}
	callRunID := d.Returned.RunID
	if d.Returned.WorkerSession != nil && d.Returned.WorkerSession.RunID != "" {
		callRunID = d.Returned.WorkerSession.RunID
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return call, answer, err
	}
	defer db.Close()
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var offerRaw, answerRaw []byte
		err := r.QueryRow(`SELECT o.payload,a.payload FROM events o JOIN events a
   ON a.object_type=o.object_type AND a.object_id=o.object_id AND a.kind=?
   WHERE o.object_type='call' AND o.kind=? AND json_extract(o.payload,'$.run_id')=?
     AND NOT EXISTS (
       SELECT 1 FROM events e
       WHERE e.object_type=o.object_type AND e.object_id=o.object_id AND e.kind IN (?,?)
     )
   ORDER BY o.seq DESC LIMIT 1`, callAnswered, callOffered, callRunID, callDelivered, callClosed).Scan(&offerRaw, &answerRaw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(offerRaw, &call); err != nil {
			return err
		}
		if err := json.Unmarshal(answerRaw, &answer); err != nil {
			return err
		}
		if answer.CallID != call.CallID || call.ItemID != d.ItemID || strings.TrimSpace(answer.Text) == "" {
			return Externalf("invalid stored landing answer for %s", callRunID)
		}
		return nil
	})
	return call, answer, err
}

func landingAnswerForTurn(answer landingAnswer, runID, dir string) landingAnswer {
	answer.Text += fmt.Sprintf("\nTurn: %s\nScratch: %s\n", runID, dir)
	return answer
}

type landingRefusal struct {
	Tool    string               `json:"tool,omitempty"`
	Commit  string               `json:"commit,omitempty"`
	Base    string               `json:"base,omitempty"`
	Finding *landingOfferFinding `json:"finding,omitempty"`
	Answer  string               `json:"answer"`
}

// Keep historical report findings in the event log, but never use them to
// disqualify an offer in a new turn.
func (a landingAnswer) legacyReportOnly() bool {
	if a.Kind != "refused" || a.Stage != "judge" || len(a.Findings) == 0 {
		return false
	}
	for _, finding := range a.Findings {
		if finding.Scope != "report" {
			return false
		}
	}
	return true
}

func (l *Loop) landingState(ctx context.Context, itemID, runID, session string) (map[string]any, error) {
	state := map[string]any{"open": []landingOffer{}, "refused": []landingRefusal{}}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT o.payload, a.payload,
    EXISTS(SELECT 1 FROM events e WHERE e.object_type='call' AND e.object_id=o.object_id AND e.kind IN (?,?))
    FROM events o LEFT JOIN events a ON a.object_type=o.object_type AND a.object_id=o.object_id AND a.kind=?
    WHERE o.object_type='call' AND o.kind=? AND json_extract(o.payload,'$.item_id')=? ORDER BY o.seq`,
			callDelivered, callClosed, callAnswered, callOffered, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		open := []landingOffer{}
		refused := []landingRefusal{}
		for rows.Next() {
			var raw, answerRaw []byte
			var finished bool
			if err := rows.Scan(&raw, &answerRaw, &finished); err != nil {
				return err
			}
			var call landingCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return err
			}
			// A session may survive into a new attempt. Only the current run owns an open call;
			// otherwise its stale entry in landing-state.json blocks every ending call in the next attempt.
			if runID != "" && call.RunID == runID && session != "" && call.SessionID == session && !finished {
				open = append(open, call.recordedOffer())
			}
			if len(answerRaw) > 0 {
				var answer landingAnswer
				if err := json.Unmarshal(answerRaw, &answer); err != nil {
					return err
				}
				if (answer.Kind == "refused" || answer.Kind == "reverted") && !answer.legacyReportOnly() {
					if call.Tool == "no_change" {
						refused = append(refused, landingRefusal{Tool: "no_change", Base: call.Base, Finding: call.Finding, Answer: answer.Text})
					} else {
						refused = append(refused, landingRefusal{Commit: call.Commit, Answer: answer.Text})
					}
				}
			}
		}
		state["open"], state["refused"] = open, refused
		return rows.Err()
	})
	return state, err
}

// designAnswerToolResultCurrent reports whether the stored result keeps the echoed worker
// conflict out of the leading payload. A committed document can contribute an answer body that
// differs from the conflict's stored summary, so the test keys on the prompt markers rather
// than requiring exact payload equality.
func designAnswerToolResultCurrent(result, answer, headSHA string) bool {
	if headSHA != "" && !strings.Contains(result, headSHA) {
		return false
	}
	answerAt := strings.Index(result, answer)
	if answerAt < 0 {
		return false
	}
	prefix := result[:answerAt]
	return !strings.Contains(prefix, "\nOBSTACLE:") && !strings.Contains(prefix, "\nTRIED:")
}

func (l *Loop) stageLandingAnswer(ctx context.Context, d Decision, spec *StageSpec) error {
	state, err := l.landingState(ctx, d.ItemID, d.RunRequest.RunID, spec.SessionID)
	if err != nil {
		return err
	}
	if retry := d.RetryCandidate; retry != nil && retry.Available {
		// An authorized retry explicitly reopens this retained candidate.
		refused := state["refused"].([]landingRefusal)
		kept := refused[:0]
		for _, entry := range refused {
			if entry.Commit != retry.HeadSHA {
				kept = append(kept, entry)
			}
		}
		state["refused"] = kept
	}
	dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
	if err := writeLandingArtifact(dir, "landing-state.json", state); err != nil {
		return err
	}
	call, answer, err := l.returnedLandingAnswer(ctx, d)
	if err != nil || answer.CallID == "" {
		return err
	}
	if d.Reason == ReasonConflictAnswered {
		conflict := d.BlockConflict
		if conflict == nil {
			stored, ok, readErr := l.conflictForItem(ctx, d.ItemID)
			if readErr != nil {
				return readErr
			}
			if ok {
				conflict = &stored
			}
		}
		if conflict != nil {
			text := resumedDesignAnswer(*conflict)
			currentAnswer := designAnswerToolResultCurrent(answer.Text, text, conflict.AnswerHead)
			if !currentAnswer {
				if conflict.AnswerHead != "" {
					text = designAnswerDetail(text, conflict.AnswerHead, conflict.AnswerDetail, "")
				}
				answer = landingAnswer{
					CallID: call.CallID,
					Kind:   "design-answer",
					Text:   "ANSWER: design-answer\n" + text,
				}
			}
		}
	}
	answer = landingAnswerForTurn(answer, d.RunRequest.RunID, dir)
	if call.Capability == run.EndingCallBlocks {
		returned := ReturnedEnding{}
		if spec.Returned != nil {
			returned = *spec.Returned
		}
		returned.Detail = answer.Text
		spec.Returned = &returned
		return nil
	}
	if call.Capability != run.EndingCallSuspends {
		return nil
	}
	if !d.RunRequest.SessionTurn || spec.SessionID != call.SessionID {
		// The call's session is not reopened (a fresh run, or a restart whose session is
		// missing), so there is no call to answer: the brief carries the outcome instead.
		returned := ReturnedEnding{}
		if spec.Returned != nil {
			returned = *spec.Returned
		}
		returned.Detail = answer.Text
		spec.Returned = &returned
		if d.RunRequest.SessionTurn && !strings.Contains(d.RunRequest.ResumePrompt, answer.Text) {
			// A resumed run in another session must still carry the answer in its prompt.
			if d.RunRequest.ResumePrompt == "" {
				d.RunRequest.ResumePrompt = answer.Text
			} else {
				d.RunRequest.ResumePrompt += "\n\n" + answer.Text
			}
		}
		return nil
	}
	if call.ItemID != d.ItemID || call.Worktree != l.laneTarget(d.LaneID) {
		return Externalf("run %s does not reopen the session for landing call %s", d.RunRequest.RunID, call.CallID)
	}
	if call.Transcript != "" {
		if err := os.WriteFile(filepath.Join(dir, "landing-transcript"), []byte(call.Transcript+"\n"), 0600); err != nil {
			return err
		}
	}
	return writeLandingArtifact(dir, landingAnswerFile, answer)
}

// clearStaleLandingOffer removes any landing-offer.json (and any matching open
// entry in landing-state.json) whose recorded base differs from wantBase. When a
// run is resumed or restaged after the lane's base_sha changed, a leftover
// landing-offer.json from the earlier base would otherwise block the adapter from
// writing a fresh offer or cause validateLandingOffer to fail settle with a base
// mismatch.
func clearStaleLandingOffer(durableDir, runDir, wantBase string) error {
	wantBase = strings.TrimSpace(wantBase)
	if wantBase == "" {
		return nil
	}
	staleCallIDs := map[string]bool{}
	for _, dir := range []string{durableDir, runDir} {
		if dir == "" {
			continue
		}
		offerPath := filepath.Join(dir, landingOfferFile)
		raw, err := os.ReadFile(offerPath)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		var offer landingOffer
		if err := json.Unmarshal(raw, &offer); err != nil {
			continue
		}
		if offer.Base != "" && offer.Base != wantBase {
			if offer.CallID != "" {
				staleCallIDs[offer.CallID] = true
			}
			if err := os.Remove(offerPath); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	if durableDir == "" {
		return nil
	}
	statePath := filepath.Join(durableDir, "landing-state.json")
	stateRaw, err := os.ReadFile(statePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var state map[string]any
	if err := json.Unmarshal(stateRaw, &state); err != nil {
		return nil
	}
	openRaw, ok := state["open"].([]any)
	if !ok || len(openRaw) == 0 {
		return nil
	}
	kept := make([]any, 0, len(openRaw))
	changed := false
	for _, item := range openRaw {
		entry, ok := item.(map[string]any)
		if !ok {
			kept = append(kept, item)
			continue
		}
		callID, _ := entry["call_id"].(string)
		entryBase, _ := entry["base"].(string)
		if staleCallIDs[callID] || (entryBase != "" && entryBase != wantBase) {
			changed = true
			continue
		}
		kept = append(kept, item)
	}
	if !changed {
		return nil
	}
	state["open"] = kept
	return writeLandingArtifact(durableDir, "landing-state.json", state)
}

var landingSessionArtifactFiles = []string{
	landingAnswerFile,
	landingOfferFile,
	"landing-transcript",
	"landing-delivery",
	"landing-prompt",
	"landing-call-id",
	"landing-continue",
	"landing-seen.json",
	"landing-output",
	"landing-status",
}

// clearStaleLandingSessionArtifacts removes landing-answer.json and sibling
// landing-* delivery artifacts from a prior harness session when a run moves
// to a fresh session (FreshSession=true, SessionTurn=false), while keeping
// commit/finding-level refusals in landing-state.json.
func clearStaleLandingSessionArtifacts(durableDir, runDir string) error {
	for _, dir := range []string{durableDir, runDir} {
		if dir == "" {
			continue
		}
		for _, name := range landingSessionArtifactFiles {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	if durableDir == "" {
		return nil
	}
	statePath := filepath.Join(durableDir, "landing-state.json")
	stateRaw, err := os.ReadFile(statePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var state map[string]any
	if err := json.Unmarshal(stateRaw, &state); err != nil {
		return nil
	}
	openRaw, ok := state["open"].([]any)
	if !ok || len(openRaw) == 0 {
		return nil
	}
	state["open"] = []any{}
	return writeLandingArtifact(durableDir, "landing-state.json", state)
}

var landingAnswerDeliverySidecars = []string{
	"landing-call-id",
	"landing-prompt",
	"landing-delivery",
	"landing-continue",
}

// landingCallHeldInTranscript checks whether callID is still held in the harness
// transcript at transcriptPath. checked is false when the transcript cannot be
// inspected (absent, unreadable, or native format managed by the native runner).
func landingCallHeldInTranscript(transcriptPath, callID string) (held bool, checked bool) {
	if transcriptPath == "" || callID == "" {
		return false, false
	}
	raw, err := os.ReadFile(transcriptPath)
	if err != nil {
		return false, false
	}
	first, _, _ := strings.Cut(string(raw), "\n")
	var header struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(first), &header) == nil && header.Type == "session" {
		if header.SessionID != "" {
			return false, false
		}
		return pihelper.LandingCallHeld(transcriptPath, callID), true
	}
	code := claude.Held(transcriptPath, callID)
	return code == 0 || code == 3, true
}

// recordLandingCallDelivered appends the tool-result delivery for an answered callID unless
// the store already holds one, so a delivered answer is never staged again as an open call.
// A call the store never recorded as answered is left alone.
func recordLandingCallDelivered(ctx context.Context, storePath, callID, runID string) error {
	db, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		answered, err := judgmentSeen(tx, callAnswered, "call", callID)
		if err != nil || answered == 0 {
			return err
		}
		seen, err := judgmentSeen(tx, callDelivered, "call", callID)
		if err != nil || seen != 0 {
			return err
		}
		return appendLandingCallEvent(tx, callDelivered, callID, landingCallDelivery{Form: "tool-result", RunID: runID}, time.Now().UTC())
	})
}

// reconcileStagedLandingAnswerForResume ensures run.resume (e.g. after lease-expired)
// does not deliver a stale already-answered/delivered landing-answer.json that would
// fail with call-not-held. When the staged call is no longer held, it replaces it with
// the latest still-held answered call for the run/session, or removes the stale answer
// artifacts so the session resumes cleanly (TILLR-78).
func reconcileStagedLandingAnswerForResume(ctx context.Context, storePath, durableDir, runDir, runID, sessionID string) error {
	if durableDir == "" {
		return nil
	}
	answerPath := filepath.Join(durableDir, landingAnswerFile)
	raw, err := os.ReadFile(answerPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var staged landingAnswer
	if err := json.Unmarshal(raw, &staged); err != nil || strings.TrimSpace(staged.CallID) == "" {
		return nil
	}
	transcriptPath := ""
	if tRaw, err := os.ReadFile(filepath.Join(durableDir, "landing-transcript")); err == nil {
		transcriptPath = strings.TrimSpace(string(tRaw))
	}

	stale := false
	if storePath != "" {
		db, err := store.OpenRead(ctx, storePath)
		if err != nil {
			return err
		}
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			var finished int
			if err := r.QueryRow(
				`SELECT COUNT(*) FROM events WHERE object_type='call' AND object_id=? AND kind IN (?,?)`,
				staged.CallID, callDelivered, callClosed,
			).Scan(&finished); err != nil {
				return err
			}
			if finished > 0 {
				stale = true
			}
			if transcriptPath == "" {
				var offeredTranscript sql.NullString
				if err := r.QueryRow(
					`SELECT json_extract(payload,'$.transcript') FROM events WHERE object_type='call' AND object_id=? AND kind=? ORDER BY seq DESC LIMIT 1`,
					staged.CallID, callOffered,
				).Scan(&offeredTranscript); err == nil {
					transcriptPath = strings.TrimSpace(offeredTranscript.String)
				}
			}
			return nil
		})
		db.Close()
		if err != nil {
			return err
		}
	}
	if !stale && transcriptPath != "" {
		if held, checked := landingCallHeldInTranscript(transcriptPath, staged.CallID); checked && !held {
			stale = true
			// The active branch of the selected session no longer holds the call. When it holds
			// the call's tool result there, the answer was delivered before the restart: record
			// the delivery so no later restage offers it again as an open call.
			if storePath != "" && pihelper.LandingResultDelivered(transcriptPath, staged.CallID, sessionID) {
				if err := recordLandingCallDelivered(ctx, storePath, staged.CallID, runID); err != nil {
					return err
				}
			}
		}
	}
	if !stale {
		return nil
	}

	removeSidecars := func(includeAnswer bool) error {
		files := landingAnswerDeliverySidecars
		if includeAnswer {
			files = append([]string{landingAnswerFile}, files...)
		}
		for _, dir := range []string{durableDir, runDir} {
			if dir == "" {
				continue
			}
			for _, name := range files {
				if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
		}
		return nil
	}

	if storePath != "" {
		db, err := store.OpenRead(ctx, storePath)
		if err != nil {
			return err
		}
		var replacementCall landingCall
		var replacementAnswer landingAnswer
		var found bool
		err = db.ReadTx(ctx, func(r *store.Reader) error {
			rows, err := r.Query(`SELECT o.payload, a.payload FROM events o JOIN events a
   ON a.object_type=o.object_type AND a.object_id=o.object_id AND a.kind=?
   WHERE o.object_type='call' AND o.kind=?
     AND (json_extract(o.payload,'$.run_id')=? OR (? != '' AND json_extract(o.payload,'$.session_id')=?))
     AND NOT EXISTS (
       SELECT 1 FROM events e
       WHERE e.object_type=o.object_type AND e.object_id=o.object_id AND e.kind IN (?,?)
     )
   ORDER BY o.seq DESC`, callAnswered, callOffered, runID, sessionID, sessionID, callDelivered, callClosed)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var offerRaw, answerRaw []byte
				if err := rows.Scan(&offerRaw, &answerRaw); err != nil {
					return err
				}
				var candCall landingCall
				var candAnswer landingAnswer
				if err := json.Unmarshal(offerRaw, &candCall); err != nil {
					continue
				}
				if err := json.Unmarshal(answerRaw, &candAnswer); err != nil {
					continue
				}
				if candCall.CallID == "" || candCall.CallID == staged.CallID || candAnswer.CallID != candCall.CallID || strings.TrimSpace(candAnswer.Text) == "" {
					continue
				}
				candTranscript := strings.TrimSpace(candCall.Transcript)
				if candTranscript == "" {
					candTranscript = transcriptPath
				}
				if candTranscript != "" {
					if held, checked := landingCallHeldInTranscript(candTranscript, candCall.CallID); checked && !held {
						continue
					}
				}
				replacementCall = candCall
				replacementAnswer = candAnswer
				found = true
				break
			}
			return rows.Err()
		})
		db.Close()
		if err != nil {
			return err
		}
		if found {
			if !strings.Contains(replacementAnswer.Text, "\nTurn: ") {
				replacementAnswer = landingAnswerForTurn(replacementAnswer, runID, durableDir)
			}
			if replacementCall.Transcript != "" {
				if err := os.WriteFile(filepath.Join(durableDir, "landing-transcript"), []byte(replacementCall.Transcript+"\n"), 0600); err != nil {
					return err
				}
			}
			if err := writeLandingArtifact(durableDir, landingAnswerFile, replacementAnswer); err != nil {
				return err
			}
			return removeSidecars(false)
		}
	}
	return removeSidecars(true)
}

// Reconcile from the adapter's delivery marker or Pi's persisted transcript.
// Settlement can be retried after the result is saved but before this transaction.
func (l *Loop) reconcileLandingDelivery(ctx context.Context, d Decision) error {
	if !d.RunRequest.SessionTurn || d.Returned == nil {
		return nil
	}
	dir := run.DurableDir(l.laneDirPath(d.LaneID), d.RunRequest.RunID)
	call, answer, err := l.returnedLandingAnswer(ctx, d)
	if err != nil || answer.CallID == "" || call.Capability != run.EndingCallSuspends {
		return err
	}
	session, err := l.deliverySession(d)
	if err != nil || session == "" {
		return err
	}
	if call.Worktree != l.laneTarget(d.LaneID) || call.ItemID != d.ItemID {
		return Externalf("landing delivery identity changed for %s: call=(session %q, worktree %q, item %q), returned=(session %q, worktree %q, item %q)", d.RunRequest.RunID, call.SessionID, call.Worktree, call.ItemID, session, l.laneTarget(d.LaneID), d.ItemID)
	}
	if call.SessionID != session {
		// A tool-result replay is staged only when the call's session was reopened; a run
		// in another session without landing-answer.json has no delivery to record.
		if _, err := os.Stat(filepath.Join(dir, landingAnswerFile)); err == nil {
			return Externalf("staged landing answer session mismatch for %s: call %s expected session %q, run staged session %q", d.RunRequest.RunID, call.CallID, call.SessionID, session)
		} else if !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	marker, err := os.ReadFile(filepath.Join(dir, "landing-delivery"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	form := "tool-result"
	if strings.TrimSpace(string(marker)) == "message" {
		form = "message"
	}
	var path []byte
	if form == "tool-result" {
		path, err = os.ReadFile(filepath.Join(dir, "landing-transcript"))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	procs, err := awaitSurvivingRunProcesses(ctx, l.cfg.Store, d.RunRequest.RunID)
	if err != nil {
		return err
	}
	if len(procs) > 0 {
		return &survivingProcessesError{RunID: d.RunRequest.RunID, Step: "reconcile landing answer", Processes: procs}
	}
	if form == "tool-result" {
		answer = landingAnswerForTurn(answer, d.RunRequest.RunID, dir)
		filename := strings.TrimSuffix(string(path), "\n")
		info, err := os.Stat(filename)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return Externalf("Pi transcript for %s is not a regular file", d.RunRequest.RunID)
		}
		transcript, err := os.ReadFile(filename)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !landingResultPersisted(transcript, session, answer) {
			return nil
		}
	}
	db, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		seen, err := judgmentSeen(tx, callDelivered, "call", answer.CallID)
		if err != nil || seen != 0 {
			return err
		}
		return appendLandingCallEvent(tx, callDelivered, answer.CallID, landingCallDelivery{Form: form, RunID: d.RunRequest.RunID}, l.cfg.Now().UTC())
	})
}

// Claude Code's session file is one JSON row per line with no session header: a user row
// carries the tool_result block the harness saved when it replayed the deferred call.
// Its content is a string or text blocks, and the harness trims a trailing newline from an
// error result, so the comparison trims one from both sides.
func claudeLandingResultPersisted(transcript []byte, session string, answer landingAnswer) bool {
	type block struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		IsError   bool            `json:"is_error"`
		Content   json.RawMessage `json:"content"`
	}
	type row struct {
		Type      string `json:"type"`
		SessionID string `json:"sessionId"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	want := strings.TrimSuffix(answer.Text, "\n")
	for _, line := range strings.Split(string(transcript), "\n") {
		var r row
		if json.Unmarshal([]byte(line), &r) != nil || r.Type != "user" || (r.SessionID != "" && r.SessionID != session) {
			continue
		}
		var blocks []block
		if json.Unmarshal(r.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type != "tool_result" || b.ToolUseID != answer.CallID || !b.IsError {
				continue
			}
			var text string
			if json.Unmarshal(b.Content, &text) != nil {
				var parts []struct{ Type, Text string }
				if json.Unmarshal(b.Content, &parts) != nil || len(parts) != 1 || parts[0].Type != "text" {
					continue
				}
				text = parts[0].Text
			}
			if strings.TrimSuffix(text, "\n") == want {
				return true
			}
		}
	}
	return false
}

func nativeLandingResultPersisted(transcript []byte, session string, answer landingAnswer) bool {
	type block struct {
		Type      string `json:"type"`
		ToolUseID string `json:"tool_use_id"`
		Content   string `json:"content"`
		IsError   bool   `json:"is_error"`
	}
	type row struct {
		Type    string `json:"type"`
		Message struct {
			Role    string  `json:"role"`
			Content []block `json:"content"`
		} `json:"message"`
	}
	want := strings.TrimSuffix(answer.Text, "\n")
	lines := strings.Split(string(transcript), "\n")
	if len(lines) == 0 {
		return false
	}
	var hdr struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(lines[0]), &hdr) != nil || hdr.Type != "session" || hdr.SessionID != session {
		return false
	}
	for _, line := range lines[1:] {
		var r row
		if json.Unmarshal([]byte(line), &r) != nil || r.Type != "message" || r.Message.Role != "user" {
			continue
		}
		for _, b := range r.Message.Content {
			if b.Type == "tool_result" && b.ToolUseID == answer.CallID && b.IsError && strings.TrimSuffix(b.Content, "\n") == want {
				return true
			}
		}
	}
	return false
}

func landingResultPersisted(transcript []byte, session string, answer landingAnswer) bool {
	first, _, _ := strings.Cut(string(transcript), "\n")
	var header struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"`
	}
	if json.Unmarshal([]byte(first), &header) != nil || header.Type != "session" {
		return claudeLandingResultPersisted(transcript, session, answer)
	}
	if header.SessionID != "" {
		return nativeLandingResultPersisted(transcript, session, answer)
	}
	type entry struct {
		Type, ID, ParentID string
		Message            struct {
			Role, ToolName, ToolCallID string
			IsError                    bool
			Content                    []struct{ Type, Text string }
			Details                    landingAnswer
		}
	}
	entries := map[string]entry{}
	var leaf string
	for i, line := range strings.Split(string(transcript), "\n") {
		var e entry
		if json.Unmarshal([]byte(line), &e) != nil {
			if i == 0 {
				return false
			}
			continue
		}
		if i == 0 && (e.Type != "session" || e.ID != session) {
			return false
		}
		if i > 0 && e.ID != "" {
			entries[e.ID] = e
			leaf = e.ID
		}
	}
	for remaining := len(entries); leaf != "" && remaining > 0; remaining-- {
		e := entries[leaf]
		m := e.Message
		if e.Type == "message" && m.Role == "toolResult" && (m.ToolName == "land" || m.ToolName == "obstacle" || m.ToolName == "no_change") && m.ToolCallID == answer.CallID {
			return m.IsError && len(m.Content) == 1 && m.Content[0].Type == "text" && m.Content[0].Text == answer.Text && reflect.DeepEqual(m.Details, answer)
		}
		leaf = e.ParentID
	}
	return false
}

// Observe the same comparison as markExamined before persisting an irreversible
// refusal answer. The read is out of the writer transaction; only the drain
// owns the item's examination, and an existing native refusal is idempotent.
func (l *Loop) landingRefusalRepeats(ctx context.Context, c Candidate, refusal refusalPayload) (bool, error) {
	if refusal.Evidence == "" {
		return false, nil
	}
	switch refusal.Step {
	case RefusalGate, RefusalFence:
	case ReasonEvalFailed:
		if refusal.WorkerSession == nil {
			return false, nil
		}
	default:
		return false, nil
	}
	db, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var repeated bool
	writerID := judgeWriterRun(c)
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		var offered bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind=? AND object_type='call' AND json_extract(payload,'$.run_id')=?)`, callOffered, writerID).Scan(&offered); err != nil || !offered {
			return err
		}
		history, err := readRunHistoryForItem(r, c.ItemID, c.RunID, writerID)
		if err != nil {
			return err
		}
		chain, decisions, err := readItemChain(r, history, c.ItemID)
		if err != nil {
			return err
		}
		d := decisions[c.RunID]
		if d.BlockConflict != nil {
			return nil
		}
		_, repeated = repeatedEnding(chain, chainEnding{RunID: c.RunID, Producer: producerOf(d), Cause: refusal.Step, Key: refusal.Evidence})
		return nil
	})
	return repeated, err
}

func callAlreadyAnsweredDetail(f ItemFault) bool {
	return strings.HasSuffix(f.Detail, "already has a "+callAnswered+" event")
}

// landingOfferSession resolves the offer's session from the run's immutable staged
// copy first (as captureSession does), falling back to the lane-local artifact dir.
func landingOfferSession(root, runID, artifactDir string) (string, error) {
	if root != "" {
		id, err := ReadSessionID(RunDir(root, runID))
		if err != nil {
			return "", err
		}
		if id != "" {
			return id, nil
		}
	}
	return ReadSessionID(artifactDir)
}

// deliverySession is the session the delivery run actually ran under: its immutable
// staged copy, else the returned worker session.
func (l *Loop) deliverySession(d Decision) (string, error) {
	if l.cfg.Root != "" {
		id, err := ReadSessionID(RunDir(l.cfg.Root, d.RunRequest.RunID))
		if err != nil {
			return "", err
		}
		if id != "" {
			return id, nil
		}
	}
	if d.Returned != nil && d.Returned.WorkerSession != nil {
		return d.Returned.WorkerSession.SessionID, nil
	}
	return "", nil
}

var landingDeliveryIdentityDetail = regexp.MustCompile(`landing delivery identity changed for \S+: call=\(session "([^"]*)", worktree "([^"]*)", item "([^"]*)"\), returned=\(session "([^"]*)", worktree "([^"]*)", item "([^"]*)"\)`)

// landingDeliverySessionOnlyDetail reports whether a settle-failed detail is a
// session-only landing delivery identity mismatch: same worktree and item, different session.
func landingDeliverySessionOnlyDetail(detail string) bool {
	m := landingDeliveryIdentityDetail.FindStringSubmatch(detail)
	if m == nil {
		return false
	}
	callSession, callWorktree, callItem := m[1], m[2], m[3]
	retSession, retWorktree, retItem := m[4], m[5], m[6]
	return callSession != "" && retSession != "" && callSession != retSession &&
		callWorktree != "" && callWorktree == retWorktree && callItem != "" && callItem == retItem
}

// releaseLandingDeliveryIdentitySettleFaults clears settle-failed holds that record only a
// session mismatch on the same worktree and item; the item re-settles under the
// delivery run's own session.
func (l *Loop) releaseLandingDeliveryIdentitySettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range faults {
			if f.Reason != ReasonSettleFailed || !landingDeliverySessionOnlyDetail(f.Detail) {
				continue
			}
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: session-only landing delivery identity mismatch no longer blocks settlement\n", f.Reason, f.ItemID)
		}
	}
	return err
}

// releaseCallAlreadyAnsweredSettleFaults clears settle-failed holds written when
// settlement tried to answer a run's call that already had a call.answered event
// (for example after an in-turn surface_work answer on the same run_id), so the item
// re-settles without operator action.
func (l *Loop) releaseCallAlreadyAnsweredSettleFaults(ctx context.Context) error {
	if l.cfg.Store == "" {
		return nil
	}
	st, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer st.Close()
	at := l.cfg.Now().UTC()
	var cleared []ItemFault
	err = st.WriteTx(ctx, func(tx *store.Tx) error {
		faults, err := ReadItemFaults(tx.Reader())
		if err != nil {
			return err
		}
		for _, f := range faults {
			if f.Reason != ReasonSettleFailed || !callAlreadyAnsweredDetail(f) {
				continue
			}
			if err := clearItemFault(tx, f, at); err != nil {
				return err
			}
			cleared = append(cleared, f)
		}
		return nil
	})
	if err == nil {
		for _, f := range cleared {
			l.reportf("loop: cleared %s hold on %s: already-answered call no longer blocks settlement\n", f.Reason, f.ItemID)
		}
	}
	return err
}

// recordedCallOwner describes the run and item that already recorded a call ID as offered,
// for a duplicate-call-id hold.
func recordedCallOwner(r *store.Reader, callID string) (string, error) {
	var raw []byte
	err := r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'call' AND object_id = ? ORDER BY seq LIMIT 1`, callOffered, callID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "an earlier record", nil
	}
	if err != nil {
		return "", err
	}
	var existing landingCall
	if err := json.Unmarshal(raw, &existing); err != nil {
		return "", err
	}
	return fmt.Sprintf("run %s (item %s)", existing.RunID, existing.ItemID), nil
}
