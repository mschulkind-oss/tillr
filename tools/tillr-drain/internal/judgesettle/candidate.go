package judgesettle

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/steps"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
)

// GatedPair is the base and head commit a gate judged. A candidate that is moved onto a newer
// trunk tip after its gate fails keeps this pair, so the gate's verdict is still read against
// the binding it was written for. Its zero value means no gate has been recorded.
type GatedPair struct {
	BaseSHA string
	HeadSHA string
}

// Candidate is one item's work on one lane, as the gate, land and verdict steps see it:
// plain data, so a step that is a subprocess can be handed it on argv and a step that is a
// stub in a test can read it as a value.
//
// TickID is not a property of the candidate: it is the tick the candidate was dispatched in,
// carried here because the judgment events a step appends are correlated by run *and* tick,
// and the step is handed nothing else that knows which tick it is serving.
type Candidate struct {
	SkipGateHints    bool                    `json:"-"` // re-gate the same candidate in full before inheriting a hinted failure
	Judge            *JudgeReceipt           `json:"judge,omitempty"`
	Evaluator        *run.Request            `json:"-"`
	Writers          []flowgraph.JudgeWriter `json:"-"`
	Producers        []flowgraph.JudgeWriter `json:"-"`
	EvaluatorInputs  map[string]string       `json:"-"`
	EvaluatorTask    string                  `json:"-"`
	EvaluatedDigest  string                  `json:"-"`
	ArtifactLocators []string                `json:"-"`
	WorkPaths        []string                `json:"-"`
	FlakeClaims      []FlakeClaimEntry       `json:"flake_claims,omitempty"`
	// VerifyReplan is set on a verify-not-done refusal whose findings say the plan was
	// wrong (a reason beginning plan-wrong:); the item then returns to the plan step.
	VerifyReplan bool `json:"-"`
	// RestartOnTip is set when a gate failure was red only on an old base that the trunk
	// has already repaired and the lane was released for replay, so the next run starts
	// from the latest trunk rather than from the old candidate commit.
	RestartOnTip bool `json:"-"`
	// TrunkMoved is set when the D-GP18 undeclared-at-tip path rebased the lane onto the tip.
	TrunkMoved     bool            `json:"-"`
	VerifyFeedback *VerifyFeedback `json:"-"`
	UnmetCriteria  []string        `json:"-"`
	// PieceScope is set on a fence refusal of a piece that wrote outside its own
	// write_scope but inside its item's: the session names the piece to run again, and
	// the refusal records the escaped paths (drain/verify_return.go).
	PieceScope *PieceScopeEscape `json:"-"`
	// ReadOnlyEscape is set on a first read-only agent stage worktree boundary refusal:
	// the session names the same read-only stage to run again cleanly at nodeBase (D-JL41).
	ReadOnlyEscape *flowgraph.WorkerSession `json:"-"`
	// Runtime-only observation, sampled when the gate records a stall.
	GateCount     func() int `json:"-"`
	RefusalDetail string     `json:"refusal_detail,omitempty"`
	// RequiredFailures carries refusal evidence when the current binding's gate
	// record cannot supply it, such as after a rebase or a failed required replay.
	RequiredFailures []runhistory.EndingCheck `json:"-"`
	// BaseGreenChecks names failed candidate checks that passed on the exact base.
	BaseGreenChecks []string `json:"-"`
	// EvidenceKey, when set, is the returned ending's evidence key in place of the one its
	// step derives: a seat obstacle keys its return by the backend it leaves, so climbing
	// to the next backend is never read as an identical repeat (seat_escalation.go).
	EvidenceKey           string            `json:"-"`
	BlockConflict         *item.Conflict    `json:"block_conflict,omitempty"`
	ConflictAnswerOnTrunk bool              `json:"conflict_answer_on_trunk,omitempty"`
	SplitCall             *item.SplitCall   `json:"split_call,omitempty"`
	SplitSignals          []string          `json:"-"`
	FailingChecks         []string          `json:"-"`
	RewriteCall           *item.RewriteCall `json:"rewrite_call,omitempty"`
	FilingRead            bool              `json:"filing_read,omitempty"`
	SplitDonorRunID       string            `json:"-"`
	ItemID                string            `json:"item_id"`
	Kind                  string            `json:"kind,omitempty"`
	LaneID                string            `json:"lane_id"`
	RunID                 string            `json:"run_id"`
	// AnswerRunID is the conflict-answer design run (n1) whose statement files a conflict-answer
	// check (n2) lands; empty for every other candidate (D-WBE7).
	AnswerRunID string `json:"answer_run_id,omitempty"`
	TickID      string `json:"tick_id,omitempty"`
	// Worktree is the checkout the candidate's change lives in. For an ordinary lane it
	// is the lane worktree; for a fork-series item it is the fork checkout the item's
	// fence names, because that is where the run committed and where the gate's own
	// change lives.
	Worktree string `json:"worktree"`
	// BaseRef is the ref a fork-series candidate's delivery moves, refs/heads/patch/<fork>.
	// It is empty for an ordinary item, whose landing moves the trunk the land step reads.
	BaseRef string `json:"base_ref,omitempty"`
	// RebasedFromHead records the candidate's head before a drain-owned pre-gate rebase
	// onto a repaired trunk, so a judgment saved for that head is re-run on the rebased
	// candidate rather than held as belonging to a different candidate.
	RebasedFromHead string `json:"rebased_from_head,omitempty"`
	// ObservedTrunk is the last observed trunk tip, checked under the land lock.
	ObservedTrunk string `json:"observed_trunk,omitempty"`
	LandingKind   string `json:"landing_kind,omitempty"`
	IntakeSource  string `json:"-"`
	BaseSHA       string `json:"base_sha"`
	HeadSHA       string `json:"head_sha"`
	// WorkerHeadSHA and RetirementTreeSHA bind loop-owned maintenance to the
	// worker commit and the exact staged tree. The intent is persisted before committing,
	// so a restarted loop can recover HEAD without exempting any worker change from its fence.
	WorkerHeadSHA     string `json:"worker_head_sha,omitempty"`
	RetirementTreeSHA string `json:"retirement_tree_sha,omitempty"`
	// TakeInHeadSHA and TakeInTipSHA record the worker head and trunk tip of a take-in
	// merge made because the item's block landed after the candidate's base. The merge is
	// loop-owned, so the landed message still comes from TakeInHeadSHA.
	TakeInHeadSHA      string                   `json:"take_in_head_sha,omitempty"`
	TakeInTipSHA       string                   `json:"take_in_tip_sha,omitempty"`
	WorkerSession      *flowgraph.WorkerSession `json:"worker_session,omitempty"`
	DeferGateJudgment  bool                     `json:"-"` // an ordinary phase's result may not be the final gate verdict
	Reenabled          []string                 `json:"-"` // disabled-list entries the candidate removes; each runs once after the gate
	ReenabledErr       error                    `json:"-"` // the disabled list could not be read at base or head
	GatedForLand       bool                     `json:"-"` // set by verifyOnly when candidateGatedKind committed and handed off to Step 5
	SkipFastGateTiming bool                     `json:"-"` // relandings are outside ordinary fast-gate timing
	BypassReplayMemo   bool                     `json:"-"` // a stated trunk obstacle must run tree checks on its stated base
	// Request is the run.request that produced this candidate. It is held so a
	// conflict-fix run can be built from the same backend, command and timeout instead of
	// inventing a second request. It is not persisted: the candidate is a value a step
	// reads, and the run record is the persistent copy.
	Request *run.Request `json:"-"`
	// Seat is the seat the item asked for, carried so the conflict-fix run's decision
	// names the same seat the original dispatch did.
	Seat                  string                    `json:"-"`
	Workflow              string                    `json:"workflow,omitempty"`
	NoChange              *flowgraph.NoChangeRecord `json:"no_change,omitempty"`
	OutsideFencePaths     []string                  `json:"-"`
	CandidateChangedPaths []string                  `json:"-"` // runtime-only: changed paths captured before replay releases the lane
	ReplayCheckLogs       map[string]string         `json:"-"` // runtime-only: failing check logs from the gate outcome for case-scoped replay
	GatedBinding          GatedPair                 `json:"-"` // runtime-only: the base and head the last failed gate judged, kept after a move so its verdict still answers
	WholeCheckReplay      bool                      `json:"-"` // runtime-only: force whole-check replay (e.g. stale-fixer tip verification)
	ReplayRelease         *ReplayLaneRelease        `json:"-"` // runtime-only: release the lane before a slow gate-failure replay
	FastReturnGate        *steps.GateOutcome        `json:"-"` // runtime-only: gate failure context for changed-package fast return on base
	TrunkAcquitted        bool                      `json:"-"` // runtime-only: acquitted as trunk-already-red; keep candidate for re-gate
	TrunkFixer            *TrunkFixerHold           `json:"-"` // runtime-only: trunk fixer hold recorded for kept-candidate attribution
	MirrorRepairCount     int                       `json:"-"` // runtime-only: bounds mechanical mirror-only conflict repairs in one pass
	MechanicalRebaseCount int                       `json:"-"` // runtime-only: bounds mechanical conflict/pre-gate rebases in one pass
	LastLLMTurnAt         time.Time                 `json:"-"` // runtime-only: most recent LLM turn timestamp for gate keep-warm priority
	GateQueueWaitMS       *int64                    `json:"-"` // runtime-only: time spent waiting in the gate semaphore (ms)
	RedHeavyPassed        []string                  `json:"red_heavy_passed,omitempty"`
	RedHeavyFixers        map[string][]string       `json:"red_heavy_fixers,omitempty"`
}

// TrunkFixerHold is the trunk fixer hold a kept candidate is attributed to.
type TrunkFixerHold struct {
	FixerID       string
	RedSHA        string
	FailingChecks []string
}

// ReplayLaneRelease releases the lane before a slow gate-failure replay.
type ReplayLaneRelease struct {
	Released bool
	Release  func(context.Context, Candidate) (bool, error)
}

// ReleaseLaneBeforeReplay runs the candidate's replay-lane release once.
func (c Candidate) ReleaseLaneBeforeReplay(ctx context.Context) error {
	if c.ReplayRelease == nil || c.ReplayRelease.Released || c.ReplayRelease.Release == nil {
		return nil
	}
	released, err := c.ReplayRelease.Release(ctx, c)
	if err != nil {
		return err
	}
	if released {
		c.ReplayRelease.Released = true
	}
	return nil
}

// LaneReleasedForReplay reports whether the replay release already ran.
func (c Candidate) LaneReleasedForReplay() bool {
	return c.ReplayRelease != nil && c.ReplayRelease.Released
}

// FlakeClaimEntry is a worker-submitted claim that a failing test is an
// unrelated flake, with evidence for drain-side judgment.
type FlakeClaimEntry struct {
	Selector string `json:"selector"`
	Evidence string `json:"evidence"`
	Output   string `json:"output,omitempty"`
}

// JudgeReceipt retains the caller-owned identities and the exact checked bytes.
// It travels with the gated candidate so a retained landing needs no second judge.
type JudgeReceipt struct {
	Build         string                  `json:"tillr_build,omitempty"`
	JudgedBase    string                  `json:"judged_base,omitempty"`
	Options       item.JudgeOptions       `json:"options"`
	Raw           json.RawMessage         `json:"raw,omitempty"`
	Request       run.Request             `json:"request"`
	JudgeSession  string                  `json:"judge_session,omitempty"`
	Writers       []flowgraph.JudgeWriter `json:"writers,omitempty"`
	Producers     []flowgraph.JudgeWriter `json:"producers,omitempty"`
	Inputs        map[string]string       `json:"inputs,omitempty"`
	EvaluatorTask string                  `json:"evaluator_task,omitempty"`
	// SelfJudgeRetried records that a refusal for self-judging was already answered
	// by one judge retry in this judge lineage. It is set on the refused receipt
	// before the retry is dispatched and carried onto the retry's receipt, so a loop
	// restart cannot grant a second retry.
	SelfJudgeRetried bool `json:"self_judge_retried,omitempty"`
	// Legacy marks a pre-upgrade receipt; it is never written back.
	Legacy bool `json:"-"`
}

// The retired field distinguishes pre-upgrade receipts from incomplete new
// receipts. Its value is never used as authority or written back.
func (r *JudgeReceipt) UnmarshalJSON(raw []byte) error {
	type receipt JudgeReceipt
	var decoded receipt
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	var old struct {
		Options struct{ GrantID json.RawMessage } `json:"options"`
	}
	if err := json.Unmarshal(raw, &old); err != nil {
		return err
	}
	*r = JudgeReceipt(decoded)
	r.Legacy = old.Options.GrantID != nil
	return nil
}

// ReenablesTests reports whether the candidate removes disabled-list entries or could
// not read the list.
func (c Candidate) ReenablesTests() bool { return len(c.Reenabled) > 0 || c.ReenabledErr != nil }

// VerifyFindingRecord is one recorded verify finding.
type VerifyFindingRecord struct {
	Criterion string               `json:"criterion"`
	Reason    string               `json:"reason"`
	Snapshot  string               `json:"snapshot,omitempty"`
	Findings  item.VerdictFindings `json:"findings,omitempty"`
}

// Text is the finding's criterion and reason on one line.
func (f VerifyFindingRecord) Text() string { return f.Criterion + ": " + f.Reason }

// VerifyFeedback is a verify-not-done refusal's recorded findings.
type VerifyFeedback struct {
	Findings            []VerifyFindingRecord    `json:"findings"`
	Passed              []string                 `json:"passed,omitempty"`
	EarlierFindingFates item.EarlierFindingFates `json:"earlier_finding_fates,omitempty"`
	Examined            *item.VerdictExamined    `json:"examined,omitempty"`
	// NoChange marks a verdict that refused a worker's no_change claim, so two
	// consecutive identical refusals of such claims can be told from a repaired loop.
	NoChange bool `json:"no_change,omitempty"`
}

// PieceScopeEscape is a piece-scope fence refusal's return: the piece's session to run
// again and the paths it changed outside its write_scope.
type PieceScopeEscape struct {
	Session *flowgraph.WorkerSession
	Paths   []string
}

// PendingTakeIn reports a recorded trunk take-in that no retirement binding covers yet.
func (c Candidate) PendingTakeIn() bool {
	return c.TakeInTipSHA != "" && c.RetirementTreeSHA == "" && c.WorkerHeadSHA == ""
}

// ClearTakeIn drops a take-in record once the candidate's commits are rewritten.
func (c *Candidate) ClearTakeIn() { c.TakeInHeadSHA, c.TakeInTipSHA = "", "" }
