// Reference: docs/reference/tillr-muse-backend.md
package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
	"github.com/mschulkind-oss/tillr-drain/internal/competition"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-drain/internal/depnotice"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/evidencebrief"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"github.com/mschulkind-oss/tillr-drain/internal/openquestions"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr-drain/internal/sharedlanedeps"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/ephemeraltag"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// SessionIDFile (session.go) is the harness session this run is launched under. It is staged
// beside the brief because every adapter resolves its inputs relative to the brief, and
// `run-pi` reads exactly this name there.

func compactRouteHandoff(handoff string) string {
	if handoff == "" {
		return ""
	}
	return "\n## Compact route handoff\n" + handoff + "\n"
}

// StageSpec is one dispatch as the stager reads it: the request's identity, the values the
// brief's header carries, and the commit the worktree is pinned to.
type StageSpec struct {
	BreakerTrigger         string
	BreakerRetryBrief      string
	Policy                 *Policy // policy in force at dispatch; seats are brief context, not adapter options
	Kind                   string
	IntakeSource           string
	DocumentBlockItem      bool // declared by a document block: no filed request words
	Isolated               bool // parallel readers keep their own adapter metadata
	Continue               bool
	PreviousRunID          string
	Node                   *WorkflowStage
	InputPaths             map[string][]NodeInput
	CompetitionJudge       *competition.JudgeStaging
	PreviousReport         string
	PreviousReportText     string
	BlockConflict          *item.Conflict
	ObstacleAmendmentFacts string
	// PromotedRequestJudge marks the judge of a Principle-Zero-promoted request: its brief
	// carries the promoted task and the fixed request criteria, as the landing review does.
	PromotedRequestJudge bool
	SplitCall            *item.SplitCall
	SplitCallWords       string
	SplitCallFindings    string
	// SplitCallProposal is a mechanic split call's cause-to-part map, rendered for the brief.
	SplitCallProposal    string
	SplitCallAmendments  []item.Amendment
	RewriteCall          *item.RewriteCall
	RewriteCallBrief     *amendmentBriefContext
	FilingRead           bool
	FilingReadCriteria   []amendmentCriterion
	FilingReadOutDir     string
	FilingReadAllowed    []string
	LeftUndone           []item.LeftUndoneEntry
	LeftUndoneBrief      *leftUndoneBriefContext
	RepeatedUnfixed      *verifyRepeatedUnfixed
	RepeatedUnfixedBrief *repeatedUnfixedBriefContext
	LaneID               string
	ItemID               string
	RunID                string
	Backend              string
	BaseSHA              string
	ItemBaseSHA          string
	WorkingDir           string

	// KeptItemBaseSHA is the offer boundary when a dispatch keeps a candidate.
	// KeptHeadSHA, when set, materializes that candidate in the checkout; an
	// in-place continuation can already have the candidate checked out.
	KeptItemBaseSHA string
	KeptHeadSHA     string
	TimeoutMS       int
	// EndingCapability is the adapter probe at dispatch; a retained session keeps its staged form.
	EndingCapability string
	// SessionID pins the harness session this dispatch runs under. Empty mints a UUID: a
	// lane is reused by unrelated runs, so the id beside the brief describes the last run
	// there and reading it back would hand one item's transcript to the next (sessionIDFor).
	// Only a continuation of a run names an id, and a resume is the caller that does.
	SessionID string
	// SessionHandoff is the compact context given to a cold session on a changed route.
	SessionHandoff string
	// The restored checkout head is distinct from BaseSHA, which still bounds the fence.
	DesignContinuationHead string
	// Conflict names the squash conflict a conflict-fix run answers. It is nil for an
	// ordinary dispatch; a non-nil value is what makes the brief state the conflicting
	// paths and the three-way markers rather than the item's ordinary task alone.
	Conflict        *ConflictBrief
	ConflictMarkers string
	// Returned is the earlier run's ending this dispatch carries back to the worker
	// (Decision.Returned). A non-nil value appends its evidence to the brief.
	Returned          *ReturnedEnding
	RetryCandidate    *RetryCandidate
	preservedConflict *preservedConflict
	// PinVerdict is the stale-donor proof's verdict on refs/tillr/items/<item_id> (D-ISD3).
	// The zero value is no verdict: the stager reads the pin itself after the scope gate.
	PinVerdict PinVerdict
	// ForkLane is set when the lane delivers to a fork checkout (Loop.laneForkTarget). A fork
	// lane's absent pin is never a clean start: restoreSourcePin keeps its missing-pin error.
	ForkLane bool
	// CarriedPreserved is the preserved donor an operator retry carries forward (D-ORPD2).
	// Its replay is applied before staging; the brief names it after the ref listing.
	CarriedPreserved *PreservedWork
	WorktreePrepared bool
	// checkInputs are the files the read-only check of a conflict answer is staged with,
	// as (name, body) pairs: the blocked item's statement and any prior contradictions.
	checkInputs [][2]string
	// checkHeadSHA is the candidate HEAD a conflict answer's check audits (the answer's commits).
	checkHeadSHA string
	// AnswerRunID is the conflict-answer run a check stage audits; its amendment-statement.json
	// is staged beside the check's inputs.
	AnswerRunID string
	// checkObjectorOnHead is true when the conflict's objector_head_sha is an ancestor of
	// checkHeadSHA, so the check may judge objector_head_sha..HEAD rather than the item base.
	checkObjectorOnHead bool
	// candidateTree is the HEAD^{tree} a candidate review node judges; its recorded offer-check
	// result is shown in the brief (D-RVE2). Empty when the node is not a candidate review.
	candidateTree string
	// RepeatedCall is the repeating-call ending this dispatch answers
	// (Decision.RepeatedCall). A non-nil value appends its note to the brief.
	RepeatedCall *RepeatedCall
	// UnreadFooter is the unread RESULT footer word that caused this step to restart.
	UnreadFooter string
	// ClassifyRetry is the reason a read-only classify node restarts once (see classifyRetryNotice).
	ClassifyRetry string
	// TrunkRedNotice carries open trunk-fixer notices when staging a non-fixer run
	// while the trunk is red (OQ-GP7), so the worker does not spend its run on a failure
	// it did not cause.
	TrunkRedNotice string
	// TrunkRepair marks a trunk-repair task (loaded from the stored item or set in tests).
	TrunkRepair     bool
	BaseAdvanceNote string
	// AllowsNoChange is true on a single-worker@v1 work run or a planned-build@v1 plan run.
	AllowsNoChange bool
	// ConflictAnswerOnTrunk is true when a conflict-answer@v1 run was staged on current
	// trunk tip rather than pinned to BlockConflict.ObjectorHeadSHA.
	ConflictAnswerOnTrunk bool
	// RestartResetTo, when non-empty, resets and cleans the lane worktree to
	// this revision inside Stage after spec validation and before reading HEAD
	// for baseSHA or reconciling shared dependencies.
	RestartResetTo string
	// AllowedPaths carries the item or node path scope into worktree staging so
	// opt-in sparse-checkout exclusions can hide untouched asset directories.
	AllowedPaths []string
}

func allowsSingleWorkerNoChange(w *Workflow, stage *WorkflowStage, selected, itemID string, _ bool, blockConflict *item.Conflict, conflict *ConflictBrief, deskDocument string) bool {
	if blockConflict != nil || conflict != nil || deskDocument != "" || item.IsCommentItem(itemID) || IsGeneratedRepair(itemID) || stage != nil && stage.Seat == "verify" {
		return false
	}
	if w == nil {
		return selected == "" || selected == singleWorkerWorkflow
	}
	if w.Name != "single-worker" || w.Version != 1 || stage == nil {
		return false
	}
	return stage.ID == "work" && (stage.Kind == "" || stage.Kind == "agent") && stage.Access == "write"
}

func allowsPlanNoChange(w *Workflow, stage *WorkflowStage, itemID string, _ bool, blockConflict *item.Conflict, conflict *ConflictBrief, deskDocument string) bool {
	if blockConflict != nil || conflict != nil || deskDocument != "" || item.IsCommentItem(itemID) || IsGeneratedRepair(itemID) {
		return false
	}
	if w == nil || w.Name != "planned-build" || w.Version != 1 || w.Revision != 0 || stage == nil {
		return false
	}
	return stage.ID == "plan" && (stage.Kind == "" || stage.Kind == "agent") && stage.Seat == "plan" && stage.Access == "read_only"
}

// Stager produces the lane directory one run needs: its worktree, its brief, its fence and
// the sha it was staged from. It is an interface because the loop's tests drive a run
// without a template, and because a second lane layout would be a second implementation of
// this contract rather than a flag on one.
type Stager interface {
	// Stage prepares one lane directory, and answers an error when it cannot. Every error
	// it answers is infrastructure-class: nothing it refuses has learned anything about the
	// item's work.
	Stage(ctx context.Context, spec StageSpec) error
}

// LaneStager is the real stager: a lane directory under the lane root, holding a git
// worktree of the drained repository, a brief rendered from the tracked template, the fence
// and the base sha.
//
// It stages from a base sha the caller pinned — the trunk's tip, read before the tick — and
// never from a ref it resolves itself, so a trunk that moves mid-tick cannot become a run's
// base (design §1: what a step reads is resolved once and handed to it explicitly).
type LaneStager struct {
	ContextDAG bool
	// Root is the repository the lane worktree is a worktree of.
	Root string
	// LaneRoot is where the lane directories live.
	LaneRoot string
	// Store is the store the item is read from.
	Store string
	// Template is the tracked brief template, tools/tillr-run/backends/brief-template.md.
	Template string
	// Now is the injected clock the brief's date is stamped from.
	Now func() time.Time
	// TrunkRef names the landing branch; empty reads .tillr.toml or defaults to main.
	TrunkRef string
	// Questions answers a fresh questions index per staging, so a worker brief can list the
	// open questions of the item's design document. Nil leaves the section out.
	Questions func(context.Context) QuestionSource
	// GitEnv is extra NAME=value entries for git subprocesses; nil uses the process environment.
	GitEnv []string
	// CharterDir is the resolved charter bundle directory (if any), used to resolve relative brief_template paths.
	CharterDir string
	// RemovalReaper drains worktrees staged for asynchronous removal by a running loop.
	RemovalReaper *scratchclean.Reaper
}

// openQuestionsSection is the worker brief's open-question guard (design
// docs/reference/tillr-per-step-question-holds.md Section 3.2). It is empty for a design plan run,
// a block-conflict or split-call run, a comment, an item with no design document, and a
// document with nothing open.
func (s *LaneStager) openQuestionsSection(ctx context.Context, recorded stagedItem, spec StageSpec) (string, error) {
	if s.Questions == nil || recorded.DesignDoc == "" || isDesignItemStaged(recorded) || spec.BlockConflict != nil || spec.SplitCall != nil || spec.RewriteCall != nil || spec.FilingRead || spec.RepeatedUnfixed != nil || item.IsCommentItem(recorded.ItemID) {
		return "", nil
	}
	r, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return "", err
	}
	defer r.Close()
	var waits item.QuestionWaits
	if err := r.ReadTx(ctx, func(tx *store.Reader) error {
		all, err := item.ReadQuestionWaits(tx)
		waits = all[recorded.ItemID]
		return err
	}); err != nil {
		return "", err
	}
	return openquestions.Brief(s.Questions(ctx), recorded.DesignDoc, waits), nil
}

func (s *LaneStager) trunkRef() string {
	if s.TrunkRef != "" {
		return s.TrunkRef
	}
	return trunkBranchFor(s.Root)
}

// Stage writes one lane directory. The order is deliberate: the item is read and the brief
// rendered before anything is created or moved, so a brief that cannot be filled refuses
// without leaving a worktree behind, and a lane whose tree is somebody's unlanded work is
// refused before the brief is written over the evidence.
func (s *LaneStager) Stage(ctx context.Context, spec StageSpec) (retErr error) {
	endRead := timeHandoffPhase(ctx, "stage_read")
	if err := checkItemID(spec.ItemID); err != nil {
		endRead()
		return err
	}
	if err := checkLaneID(spec.LaneID); err != nil {
		endRead()
		return err
	}
	def, err := s.readDefinition(ctx)
	if err != nil {
		endRead()
		return err
	}
	if def.Completes != "landing" {
		endRead()
		return s.stagePlain(ctx, spec, def)
	}
	if spec.BaseSHA == "" {
		endRead()
		return Usagef("staging %s needs a base sha: a run is staged from a sha pinned before launch, never from whatever the trunk says at launch time", spec.RunID)
	}
	if spec.KeptHeadSHA != "" && spec.KeptItemBaseSHA == "" {
		endRead()
		return Usagef("staging kept candidate %s needs its recorded item base", spec.KeptHeadSHA)
	}
	if err := checkRunID(spec.RunID); err != nil {
		endRead()
		return err
	}
	isNodeCheckout := strings.HasPrefix(spec.WorkingDir, "nodes/") && !strings.Contains(spec.WorkingDir, "..")
	if spec.WorkingDir != WorktreeDir && !isNodeCheckout {
		endRead()
		return Usagef("the request's working_dir is %q, want %q: the lane layout the brief template fixes puts the run in <lane-dir>/%s, and a request naming another directory would run the adapter outside the worktree staging prepared",
			spec.WorkingDir, WorktreeDir, WorktreeDir)
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	laneDir := filepath.Join(s.LaneRoot, spec.LaneID)
	primaryWorktree := filepath.Join(laneDir, WorktreeDir)
	worktree := primaryWorktree
	if isNodeCheckout {
		worktree = filepath.Join(laneDir, spec.WorkingDir)
	}

	recorded, err := s.readItem(ctx, spec.ItemID)
	if err != nil {
		endRead()
		return err
	}
	spec.TrunkRepair = spec.TrunkRepair || recorded.TrunkRepair
	if spec.BlockConflict != nil {
		recorded.AllowedPaths = blockConflictPaths(recorded, *spec.BlockConflict)
	}
	predictedAllowed := append([]string(nil), recorded.AllowedPaths...)
	delivery := recorded.Delivery
	if spec.BlockConflict != nil || spec.SplitCall != nil || spec.RewriteCall != nil || spec.FilingRead || len(spec.LeftUndone) > 0 || repeatedUnfixedApplies(spec) || (spec.Node != nil && classificationNode(*spec.Node)) {
		delivery = deliveryDecision{}
	}
	if spec.BlockConflict == nil {
		recorded.AllowedPaths = nil
	}
	if spec.KeptHeadSHA != "" && spec.KeptItemBaseSHA == spec.KeptHeadSHA {
		// A kept candidate offered against its own head offers an empty range, and the
		// work already committed then falls outside every later base..head. Recover the
		// boundary the candidate diverged from the trunk at; leave the value alone when
		// the head is already on the trunk, since no earlier boundary exists.
		if mb, mbErr := s.git(ctx, s.Root, "merge-base", s.trunkRef(), spec.KeptHeadSHA); mbErr == nil {
			if mb = strings.TrimSpace(mb); mb != "" && mb != spec.KeptHeadSHA {
				spec.KeptItemBaseSHA = mb
			}
		}
	}
	pinVerdict, pvErr := s.effectivePinVerdict(ctx, spec)
	if pvErr != nil {
		endRead()
		return pvErr
	}
	spec.PinVerdict = pinVerdict
	target, targetKind := primaryWorktree, "lane worktree"
	if spec.RestartResetTo != "" {
		if _, err := s.git(ctx, target, "reset", "--hard", spec.RestartResetTo); err != nil {
			endRead()
			return Externalf("reset workflow lane: %v", err)
		}
		if _, err := s.git(ctx, target, "clean", "-fd"); err != nil {
			endRead()
			return Externalf("clean workflow lane: %v", err)
		}
	}
	baseSHA := spec.BaseSHA
	itemBaseSHA := baseSHA
	worktreeSpec := spec
	restoredFromPin := ""
	// restartedAtBase is set when an absent pin started the collected lane at spec.BaseSHA, which
	// is then the item base (restoreCollectedWorktree; D-ISD3, Test 13).
	restartedAtBase := false
	if !isPoolLaneName(spec.LaneID) {
		if _, statErr := os.Stat(primaryWorktree); os.IsNotExist(statErr) {
			if spec.Continue {
				if rErr := s.restoreCollectedWorktree(ctx, spec, laneDir, primaryWorktree); rErr != nil {
					endRead()
					return Externalf("restoring collected worktree for %s: %v", spec.ItemID, rErr)
				}
				restartedAtBase = spec.PinVerdict.Kind == PinVerdictAbsent && spec.KeptHeadSHA == "" && spec.ItemID != ""
			} else if spec.KeptHeadSHA == "" &&
				((spec.Returned != nil && spec.Returned.Cause != RefusalConflict && spec.Returned.Cause != RefusalReverted && spec.Returned.Cause != RefusalLiveRun) ||
					spec.DesignContinuationHead != "") {
				// A retry candidate with no kept head, or a conflict/revert/live-run return
				// whose conversation continues on the latest trunk, is never restored from
				// the item pin: the run records the trunk tip as its base, and a lane at the
				// stale pin would not descend from it.
				switch spec.PinVerdict.Kind {
				case PinVerdictAbsent, PinVerdictDropped:
					// Proved absent or stale: nothing is restored from the pin.
				case PinVerdictKeep:
					worktreeSpec.BaseSHA = spec.PinVerdict.SHA
					restoredFromPin = spec.PinVerdict.SHA
				default:
					if pinned, pErr := s.git(ctx, s.Root, "rev-parse", "--verify", itemPinRef(spec.ItemID)+"^{commit}"); pErr == nil {
						if sha := strings.TrimSpace(pinned); sha != "" {
							worktreeSpec.BaseSHA = sha
							restoredFromPin = sha
						}
					}
				}
			}
		}
	}
	if spec.KeptHeadSHA != "" {
		worktreeSpec.BaseSHA = spec.KeptHeadSHA
	}
	if spec.KeptItemBaseSHA != "" {
		// Where the checkout starts (or a prior node started) does not bound
		// the offer. Every kept candidate is offered against its recorded item base.
		if spec.Continue {
			if head, hErr := s.git(ctx, target, "rev-parse", "HEAD"); hErr == nil {
				if head = strings.TrimSpace(head); head != "" && spec.KeptItemBaseSHA == head {
					if mb, mbErr := s.git(ctx, s.Root, "merge-base", s.trunkRef(), head); mbErr == nil {
						if mb = strings.TrimSpace(mb); mb != "" && mb != head {
							spec.KeptItemBaseSHA = mb
						}
					}
				}
			}
		}
		baseSHA, itemBaseSHA = spec.KeptItemBaseSHA, spec.KeptItemBaseSHA
	}
	itemAllowed := append([]string(nil), recorded.AllowedPaths...)
	if spec.Node != nil {
		if spec.KeptHeadSHA != "" && spec.KeptItemBaseSHA != "" && spec.Node.Access == "read_only" {
			baseSHA = spec.KeptHeadSHA
		}
		if spec.Continue && spec.KeptItemBaseSHA == "" {
			if restartedAtBase {
				itemBaseSHA = spec.BaseSHA
			} else if spec.ItemBaseSHA != "" {
				itemBaseSHA = spec.ItemBaseSHA
			} else {
				baseDir := laneDir
				if spec.PreviousRunID != "" {
					runDir := RunDir(s.Root, spec.PreviousRunID)
					if _, statErr := os.Stat(filepath.Join(runDir, ItemBaseSHAFile)); statErr == nil {
						baseDir = runDir
					} else if _, statErr := os.Stat(filepath.Join(runDir, BaseSHAFile)); statErr == nil {
						baseDir = runDir
					}
				}
				raw, err := os.ReadFile(filepath.Join(baseDir, ItemBaseSHAFile))
				if os.IsNotExist(err) {
					// Before per-node scopes, base_sha retained the original item
					// base across nodes. Migrate that recorded legacy boundary;
					// never substitute the current trunk or target head.
					raw, err = os.ReadFile(filepath.Join(baseDir, BaseSHAFile))
				}
				if err != nil {
					if os.IsNotExist(err) && spec.ItemBaseSHA != "" {
						itemBaseSHA = spec.ItemBaseSHA
					} else {
						endRead()
						return Externalf("reading the item's base: %v", err)
					}
				} else {
					itemBaseSHA = strings.TrimSpace(string(raw))
				}
			}
			head, err := s.git(ctx, target, "rev-parse", "HEAD")
			if err != nil {
				endRead()
				return err
			}
			baseSHA = strings.TrimSpace(head)
		}
		node := *spec.Node
		scope, err := node.ScopePaths(itemAllowed)
		if err != nil {
			endRead()
			return err
		}
		recorded.AllowedPaths = scope
	}
	endRead()
	endBrief := timeHandoffPhase(ctx, "stage_brief")
	// The brief names the same absolute scratch directory `run exec` exports.
	durableBase := laneDir
	if isNodeCheckout {
		durableBase = filepath.Dir(worktree)
	}
	durableDir, err := filepath.Abs(run.DurableDir(durableBase, spec.RunID))
	if err != nil {
		endBrief()
		return Internalf("resolving the run's scratch directory under %s: %v", durableBase, err)
	}
	var liveLogs []string
	if spec.Returned != nil && spec.Returned.Cause == RefusalLiveRun {
		if liveLogs, err = liverun.StageFailureLogs(durableDir, spec.Returned.Checks); err != nil {
			return Externalf("staging the live failure logs under %s: %v", durableDir, err)
		}
	}
	requestWords, err := requestWordsFor(ctx, s.Store, spec.ItemID)
	if err != nil {
		return err
	}
	recorded.FiledRequest = requestWords != nil
	spec.DocumentBlockItem = requestWords == nil
	if judgeWorkflowNode(spec) && requestWords != nil {
		itemText, _, err := docintake.RequestLandingContext(ctx, s.Root, s.Store, spec.ItemID, recorded.Seat)
		if err != nil {
			return err
		}
		spec.PromotedRequestJudge = itemText != ""
	}
	if spec.SplitCall != nil {
		if spec.SplitCallWords == "" && requestWords != nil {
			spec.SplitCallWords = string(requestWords)
		}
		if spec.SplitCallFindings == "" {
			findings, ferr := readSplitCallFindings(ctx, s.Store, spec.SplitCall.RunID)
			if ferr != nil {
				return ferr
			}
			spec.SplitCallFindings = findings
		}
		if spec.SplitCallProposal == "" {
			proposal, perr := readMechanicProposal(ctx, s.Store, *spec.SplitCall)
			if perr != nil {
				return perr
			}
			spec.SplitCallProposal = proposal
		}
		if spec.SplitCallWords != "" && len(spec.SplitCallAmendments) == 0 {
			db, err := store.OpenRead(ctx, s.Store)
			if err != nil {
				return err
			}
			err = db.ReadTx(ctx, func(r *store.Reader) error {
				var aerr error
				spec.SplitCallAmendments, aerr = item.Amendments(r, spec.ItemID)
				return aerr
			})
			db.Close()
			if err != nil {
				return err
			}
		}
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating split-call scratch directory %s: %v", durableDir, err)
		}
	}
	if spec.RewriteCall != nil {
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating rewrite-call scratch directory %s: %v", durableDir, err)
		}
		if spec.RewriteCallBrief == nil {
			bctx := amendmentBriefContext{
				Call:       *spec.RewriteCall,
				Flaws:      item.RequestFlaws(),
				DurableDir: durableDir,
			}
			if requestWords != nil {
				bctx.RequestWords = string(requestWords)
			}
			db, err := store.OpenRead(ctx, s.Store)
			if err != nil {
				return err
			}
			err = db.ReadTx(ctx, func(r *store.Reader) error {
				var rerr error
				bctx.Criteria, rerr = readAmendmentCriteria(r, spec.ItemID)
				if rerr != nil {
					return rerr
				}
				bctx.EarlierAmendments, rerr = item.Amendments(r, spec.ItemID)
				if rerr != nil {
					return rerr
				}
				bctx.LastRejectionReason, rerr = readRewriteLastRejection(r, spec.RewriteCall.CallID)
				return rerr
			})
			db.Close()
			if err != nil {
				return err
			}
			if spec.RetryCandidate != nil && spec.RetryCandidate.BaseSHA != "" && spec.RetryCandidate.HeadSHA != "" && spec.RetryCandidate.HeadSHA != spec.RetryCandidate.BaseSHA {
				if diff, derr := s.git(ctx, target, "diff", spec.RetryCandidate.BaseSHA+".."+spec.RetryCandidate.HeadSHA); derr == nil {
					bctx.CandidateDiff = diff
				}
			}
			spec.RewriteCallBrief = &bctx
		}
	}
	if spec.FilingRead {
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating filing-read scratch directory %s: %v", durableDir, err)
		}
		outDir := durableDir
		if s.Root != "" {
			outDir = nodeOutputsDir(s.Root, spec.RunID)
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				return Externalf("creating filing-read output directory %s: %v", outDir, err)
			}
		}
		spec.FilingReadOutDir = outDir
		spec.FilingReadAllowed = append([]string(nil), recorded.AllowedPaths...)
		if s.Store != "" {
			if db, rerr := store.OpenRead(ctx, s.Store); rerr == nil {
				_ = db.ReadTx(ctx, func(r *store.Reader) error {
					spec.FilingReadCriteria, _ = readAmendmentCriteria(r, spec.ItemID)
					return nil
				})
				db.Close()
			}
		}
	}
	if len(spec.LeftUndone) > 0 {
		lctx := leftUndoneBriefContext{
			ItemID:       spec.ItemID,
			Entries:      spec.LeftUndone,
			Flaws:        item.RequestFlaws(),
			RequestWords: string(requestWords),
			DurableDir:   durableDir,
		}
		if s.Store != "" {
			if db, rerr := store.OpenRead(ctx, s.Store); rerr == nil {
				_ = db.ReadTx(ctx, func(r *store.Reader) error {
					lctx.Criteria, _ = readAmendmentCriteria(r, spec.ItemID)
					lctx.EarlierAmendments, _ = item.Amendments(r, spec.ItemID)
					lctx.LastRejectionReason, _ = readRewriteLastRejection(r, spec.ItemID)
					return nil
				})
				db.Close()
			}
		}
		if spec.KeptHeadSHA != "" && spec.KeptItemBaseSHA != "" {
			if diff, derr := s.git(ctx, target, "diff", spec.KeptItemBaseSHA+".."+spec.KeptHeadSHA); derr == nil {
				lctx.CandidateDiff = diff
			}
		}
		spec.LeftUndoneBrief = &lctx
	}
	if repeatedUnfixedApplies(spec) {
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating repeated-unfixed scratch directory %s: %v", durableDir, err)
		}
		rctx := repeatedUnfixedBriefContext{
			Escalation:   *spec.RepeatedUnfixed,
			RequestWords: string(requestWords),
			DurableDir:   durableDir,
		}
		if s.Store != "" {
			if db, rerr := store.OpenRead(ctx, s.Store); rerr == nil {
				_ = db.ReadTx(ctx, func(r *store.Reader) error {
					rctx.Criteria, _ = readAmendmentCriteria(r, spec.ItemID)
					rctx.EarlierAmendments, _ = item.Amendments(r, spec.ItemID)
					return nil
				})
				db.Close()
			}
		}
		if spec.RepeatedUnfixed.BaseSHA != "" && spec.RepeatedUnfixed.HeadSHA != "" && spec.RepeatedUnfixed.HeadSHA != spec.RepeatedUnfixed.BaseSHA {
			if diff, derr := s.git(ctx, target, "diff", spec.RepeatedUnfixed.BaseSHA+".."+spec.RepeatedUnfixed.HeadSHA); derr == nil {
				rctx.CandidateDiff = diff
			}
		}
		spec.RepeatedUnfixedBrief = &rctx
	}
	if spec.BlockConflict != nil && spec.BlockConflict.TriageVersion == "" && spec.BlockConflict.BodyRef == "" {
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating conflict scratch directory %s: %v", durableDir, err)
		}
		var criteria []amendmentCriterion
		var earlier []item.Amendment
		if s.Store != "" {
			if db, rerr := store.OpenRead(ctx, s.Store); rerr == nil {
				_ = db.ReadTx(ctx, func(r *store.Reader) error {
					criteria, _ = readAmendmentCriteria(r, spec.ItemID)
					earlier, _ = item.Amendments(r, spec.ItemID)
					return nil
				})
				db.Close()
			}
		}
		spec.ObstacleAmendmentFacts = obstacleBriefFacts(*spec.BlockConflict, criteria, earlier, item.RequestFlaws())
	}
	briefBaseSHA := baseSHA
	if judgeWorkflowNode(spec) || conflictCheckNode(spec) {
		// The judge reviews the writer's committed work from the item base, so its brief names
		// that base rather than the writer's head that a continuation stages from. A conflict
		// answer's check diffs the same item base to its candidate head.
		briefBaseSHA = itemBaseSHA
		if rebased := s.rebasedOfferBase(ctx, itemBaseSHA, offerDirsFor(laneDir, spec, durableDir)...); rebased != itemBaseSHA {
			// The landing offer moves the whole item's boundary after a rebase. Persist
			// that boundary as well as rendering it, so the judge and later landed
			// candidates cannot retain the pre-rebase item_base_sha.
			itemBaseSHA = rebased
			briefBaseSHA = rebased
		}
	}
	values, err := briefValuesFor(recorded, spec, target, targetKind, briefBaseSHA, durableDir, now().UTC())
	if err != nil {
		return err
	}
	for i := range values {
		if values[i].Placeholder == "FACTS" {
			values[i].Text = appendLaneEnvFacts(s.Root, durableDir, values[i].Text)
		}
	}
	evidenceDigest := s.stageEvidence(ctx, spec, baseSHA, durableDir, values)
	ideaTask, ideaWords, err := s.ideaTask(ctx, spec.ItemID)
	if err != nil {
		return err
	}
	if ideaTask != "" && spec.Conflict == nil && spec.BlockConflict == nil && spec.SplitCall == nil && spec.RewriteCall == nil && !spec.FilingRead && spec.RepeatedUnfixed == nil {
		for i := range values {
			if values[i].Placeholder == "TASK" {
				values[i].Text = ideaTask
			}
			// The first saved line is the intake's display title, not template
			// syntax. Its unchanged text is in the suffix along with all words.
			if values[i].Placeholder == "TITLE" {
				values[i].Text = "Design the saved idea"
			}
		}
	}
	if requestWords != nil && spec.Conflict == nil && spec.BlockConflict == nil && spec.SplitCall == nil && spec.RewriteCall == nil && !spec.FilingRead && spec.RepeatedUnfixed == nil {
		for i := range values {
			if values[i].Placeholder == "TASK" {
				values[i].Text = requestTask(s.Root, recorded, requestTaskSeat(recorded, spec))
			}
		}
	}
	if item.ProseRewriteOriginal(spec.ItemID) != "" {
		task, err := s.proseRewriteTask(ctx, spec.ItemID)
		if err != nil {
			return err
		}
		for i := range values {
			if values[i].Placeholder == "TASK" {
				values[i].Text = task
			}
		}
	}
	if item.IsCommentItem(spec.ItemID) {
		task, err := s.commentTask(ctx, spec, durableDir)
		if err != nil {
			return err
		}
		for i := range values {
			if values[i].Placeholder == "TASK" {
				values[i].Text = task
			}
		}
	}
	preservedEntries, protectedIdx, err := preservedFactsWithProtected(ctx, s.Store, spec, preservedWantRepo(s.Root))
	if err != nil {
		return err
	}
	earlier := ""
	protStart, protEnd := -1, -1
	for i, entry := range preservedEntries {
		off := len(earlier)
		earlier += "\n" + entry.Text + "\n"
		if i == protectedIdx {
			protStart, protEnd = off+1, off+1+len(entry.Text)
		}
	}
	if spec.BlockConflict == nil && spec.Conflict == nil {
		if owFacts, owErr := outsideWorkSavedRefFacts(ctx, s.Store, s.Root, spec.ItemID, itemBaseSHA); owErr != nil {
			return owErr
		} else if owFacts != "" {
			if earlier != "" {
				earlier += "\n\n" + owFacts
			} else {
				earlier = owFacts
			}
		}
	}
	if isDesignItemWithSource(spec.Kind, spec.IntakeSource, spec.ItemID) {
		nhFacts, err := s.needsHelpFindings(ctx, spec.ItemID)
		if err != nil {
			return err
		}
		if nhFacts != "" {
			if earlier != "" {
				earlier, protStart, protEnd = prependBlock(nhFacts, earlier, protStart, protEnd)
			} else {
				earlier = nhFacts
			}
		}
	}
	if spec.UnreadFooter != "" {
		reason := unreadFooterReason(spec.UnreadFooter)
		if !strings.Contains(earlier, reason) {
			if earlier != "" {
				earlier += "\n\n"
			}
			earlier += "The earlier run stopped: " + reason + "."
		}
	}
	if spec.ClassifyRetry != "" {
		if earlier != "" {
			earlier += "\n\n"
		}
		earlier += classifyRetryNotice(s.Root, spec.RunID, spec.ClassifyRetry)
	}
	if spec.preservedConflict != nil {
		earlier += spec.preservedConflict.Brief()
	}
	if spec.CarriedPreserved != nil && spec.CarriedPreserved.Ref != "" {
		earlier += fmt.Sprintf("\n\nCarried forward: the latest preserved work from run %s is at %s and was replayed onto this checkout before staging.", spec.CarriedPreserved.RunID, spec.CarriedPreserved.Ref)
	}
	if delivery.Kind == "both" {
		if delivery.ForkLanded != "" {
			earlier += fmt.Sprintf("\n\nMixed delivery: the lander published fork %s at %s. Work only on the repository part now; do not repeat the fork work.", delivery.Fork, delivery.ForkLanded)
		} else {
			earlier += "\n\nMixed delivery: work only on the fork part now. The repository part waits for the lander to publish this fork."
		}
	}
	fixerFacts, fixerCopies, err := s.prepareTrunkFixerFacts(ctx, recorded, spec)
	if err != nil {
		return err
	}
	if fixerFacts != "" {
		if earlier != "" {
			earlier, protStart, protEnd = prependBlock(fixerFacts, earlier, protStart, protEnd)
		} else {
			earlier = fixerFacts
		}
	}
	ciLogsDir := filepath.Join(durableDir, "ci.logs")
	ciFacts, ciCopies, err := HostedCIBriefFacts(ctx, s.Store, spec.ItemID, ciLogsDir)
	if err != nil {
		return Externalf("reading the hosted CI failure linked to %s: %v", spec.ItemID, err)
	}
	if ciFacts != "" {
		if earlier != "" {
			earlier += "\n\n"
		}
		earlier += ciFacts
	}
	if slowFacts, slowErr := gatespans.StageSlowProfile(s.Root, spec.ItemID, durableDir); slowErr != nil {
		return Externalf("staging the slowness profile under %s: %v", durableDir, slowErr)
	} else if slowFacts != "" {
		if earlier != "" {
			earlier += "\n\n"
		}
		earlier += slowFacts
	}
	if IsRemoteSyncItem(spec.ItemID) && spec.Conflict == nil {
		syncFacts, err := remoteSyncBriefFacts(ctx, s.Store, spec.ItemID)
		if err != nil {
			return err
		}
		if earlier != "" {
			earlier += "\n\n"
		}
		earlier += syncFacts
	}
	guard, err := s.openQuestionsSection(ctx, recorded, spec)
	if err != nil {
		return err
	}
	if guard != "" {
		if earlier != "" {
			earlier += "\n\n"
		}
		earlier += guard
	}
	trunkNotice := spec.TrunkRedNotice
	if IsRemoteSyncItem(spec.ItemID) || IsTrunkFixer(spec.ItemID) || spec.TrunkRepair {
		trunkNotice = ""
	} else if trunkNotice == "" && s.Store != "" {
		n, noticeErr := openTrunkRedNotice(ctx, s.Store)
		if noticeErr != nil {
			return storeReadErr(noticeErr)
		}
		trunkNotice = n
	}
	if trunkNotice != "" {
		if earlier != "" {
			earlier += "\n\n" + trunkNotice
		} else {
			earlier = trunkNotice
		}
	}
	if spec.BaseAdvanceNote != "" {
		if earlier != "" {
			earlier += "\n\n" + spec.BaseAdvanceNote
		} else {
			earlier = spec.BaseAdvanceNote
		}
	}
	capability := run.EndingFooter
	metadataDir := laneDir
	if isNodeCheckout {
		metadataDir = filepath.Dir(worktree)
	} else if spec.Isolated {
		metadataDir = run.NodeDir(laneDir, spec.RunID)
	}
	eligibleForCallEnding := (spec.EndingCapability == run.EndingCallSuspends || spec.EndingCapability == run.EndingCallBlocks) && !spec.Isolated && spec.BlockConflict == nil && spec.SplitCall == nil && spec.RewriteCall == nil && !spec.FilingRead && spec.BreakerTrigger == "" && spec.RepeatedUnfixed == nil && !item.IsCommentItem(spec.ItemID) &&
		((spec.Node == nil && (recorded.Seat == "" || recorded.Seat == "build")) ||
			(spec.Node != nil && spec.Node.Kind == "agent" && spec.Node.Seat == "build" && spec.Node.Access == "write"))
	if spec.SessionID != "" {
		resolved := false
		if s.Root != "" {
			var runIDs []string
			if spec.Returned != nil && spec.Returned.WorkerSession != nil && spec.Returned.WorkerSession.RunID != "" {
				runIDs = append(runIDs, spec.Returned.WorkerSession.RunID)
			}
			if spec.PreviousRunID != "" {
				runIDs = append(runIDs, spec.PreviousRunID)
			}
			for _, runID := range runIDs {
				runDir := RunDir(s.Root, runID)
				if id, err := ReadSessionID(runDir); err == nil && id == spec.SessionID {
					capability, err = stagedEndingCapability(runDir)
					if err != nil {
						return err
					}
					resolved = true
					break
				}
			}
		}
		if !resolved {
			previous, err := ReadSessionID(metadataDir)
			if err != nil {
				return err
			}
			if previous == spec.SessionID {
				capability, err = stagedEndingCapability(metadataDir)
				if err != nil {
					return err
				}
			} else if eligibleForCallEnding {
				capability = spec.EndingCapability
			}
		}
	} else if eligibleForCallEnding {
		capability = spec.EndingCapability
	}
	stagedUnprovedBase := trunkNotice != ""
	if !IsTrunkFixer(spec.ItemID) && !spec.TrunkRepair && !IsRemoteSyncItem(spec.ItemID) && s.Root != "" && itemBaseSHA != "" {
		green, greenErr := heavyGreen(ctx, s.Root)
		if greenErr == nil {
			if green == "" {
				stagedUnprovedBase = true
			} else if proved, ancErr := containsCommit(ctx, s.Root, itemBaseSHA, green); ancErr == nil && !proved {
				stagedUnprovedBase = true
			}
			predicted := fencePaths(predictedAllowed)
			if len(recorded.AllowedPaths) > 0 {
				predicted = fencePaths(recorded.AllowedPaths)
			}
			if notice, warn := scopedUnprovedBaseNotice(ctx, s.Root, s.Store, itemBaseSHA, green, capability, predicted); warn {
				if earlier != "" {
					earlier += "\n\n" + notice
				} else {
					earlier = notice
				}
			}
		}
	}
	classifyOnly := isClassifyNode(spec)
	for i := range values {
		if values[i].Placeholder == "FACTS" {
			entryStart, entryEnd := -1, -1
			if earlier != "" {
				if strings.HasPrefix(values[i].Text, "None carried:") {
					lead := len(earlier) - len(strings.TrimLeftFunc(earlier, unicode.IsSpace))
					values[i].Text = strings.TrimSpace(earlier)
					entryStart, entryEnd = shiftSpan(protStart, protEnd, -lead)
				} else if strings.HasPrefix(earlier, "\n") {
					base := len(values[i].Text)
					values[i].Text += earlier
					entryStart, entryEnd = shiftSpan(protStart, protEnd, base)
				} else {
					base := len(strings.TrimRight(values[i].Text, "\n")) + len("\n\n")
					lead := len(earlier) - len(strings.TrimLeftFunc(earlier, unicode.IsSpace))
					values[i].Text = strings.TrimRight(values[i].Text, "\n") + "\n\n" + strings.TrimSpace(earlier)
					entryStart, entryEnd = shiftSpan(protStart, protEnd, base-lead)
				}
			}
			if !classifyOnly {
				bound := filepath.Join(durableDir, "facts-carried.log")
				if protectedIdx >= 0 {
					prot := preservedEntries[protectedIdx]
					if entryStart < 0 || entryEnd > len(values[i].Text) || values[i].Text[entryStart:entryEnd] != prot.Text {
						return Externalf("locating the protected preserved entry %s in Facts carried", prot.Ref)
					}
					values[i].Text, err = boundedoutput.BoundPreserving(values[i].Text, prot.Ref, prot.Text, prot.Compact, entryStart, entryEnd, bound)
				} else {
					values[i].Text, err = boundedoutput.Bound(values[i].Text, bound)
				}
				if err != nil {
					return Externalf("bounding Facts carried: %v", err)
				}
			}
		}
	}
	var brief, ending string
	var methodSel workingMethodsSelectResult
	if !classifyOnly {
		if s.Store != "" {
			fence := predictedAllowed
			if len(recorded.AllowedPaths) > 0 {
				fence = recorded.AllowedPaths
			}
			taskPaths := extractTaskPathsForMethod(recorded.Title, recorded.BodyRef)
			var methodText string
			methodText, methodSel = selectStageWorkingMethods(ctx, s.Root, s.Store, spec.ItemID, spec.RunID, fence, taskPaths)
			if methodText != "" {
				for i := range values {
					if values[i].Placeholder == "METHOD" {
						values[i].Text += methodText
					}
				}
			}
		}
		brief, err = renderBriefWithEnding(s.Template, recorded.ItemID, values, capability)
		if err != nil {
			return err
		}
		if spec.SplitCall != nil {
			brief = splitCallReadOnlyBrief(brief, durableDir)
		}
		if spec.Node != nil && planReadOnlyNode(*spec.Node) {
			brief = planSeatReadOnlyBrief(brief, durableDir)
		}
		if capability == run.EndingCallSuspends || capability == run.EndingCallBlocks {
			// Node instructions and carried context belong before the closing contract.
			at := strings.LastIndex(brief, "\n## Finishing\n")
			brief, ending = brief[:at], brief[at:]
			if spec.Node != nil && plannedWritePiece(*spec.Node) {
				ending = strings.Replace(ending, callEndingRequired, "If the piece needs no change, finish with the footer described above.\nOtherwise, this run ends with one tool call; a message without it is not an ending.", 1)
			}
			if spec.AllowsNoChange {
				ending = addNoChangeToFinishing(ending)
			}
		}
	}
	spec.EndingCapability = capability
	if !classifyOnly {
		if item.IsCommentItem(spec.ItemID) {
			brief = strings.Replace(brief, "When the work is done, **commit it in the target worktree**", "For a reply-only answer, the task's no-commit exception overrides the ordinary commit requirement below.\n\nWhen the work is done, **commit it in the target worktree**", 1)
		}
		if c := spec.RetryCandidate; c != nil && c.Available && spec.preservedConflict != nil {
			brief += fmt.Sprintf("\n## Retried candidate\n\nPrevious run: %s. The kept candidate %s (original base %s) is available for inspection, but was not checked out because this run starts on the trunk to resolve the kept-work conflict.\n\nPrevious hold:\n\n%s\n", c.RunID, c.HeadSHA, c.BaseSHA, quoteBriefLines(c.Detail))
		} else {
			brief += retryCandidateBrief(spec.RetryCandidate)
		}
		if spec.Returned != nil {
			previous := returnedBrief(*spec.Returned)
			if strings.TrimSpace(spec.ConflictMarkers) != "" {
				previous += "\nConflict markers from merging onto the current trunk are written at: " + filepath.Join(durableDir, "conflict-markers.txt") + ".\n"
			}
			if evidenceDigest != "" {
				previous = "\n## Evidence\n\n" + evidenceDigest + "\n" + previous
			}
			if capability == run.EndingCallSuspends || capability == run.EndingCallBlocks {
				previous = strings.TrimSuffix(previous, "\n"+ObstacleContract+"\n")
			}
			brief += previous + liveLogsBrief(liveLogs)
		}
		if spec.RepeatedCall != nil {
			brief += repeatedCallBrief(*spec.RepeatedCall)
		}
	}
	endBrief()
	if !spec.Continue && !spec.WorktreePrepared {
		worktreeSpec.AllowedPaths = append([]string(nil), recorded.AllowedPaths...)
		endWT := timeHandoffPhase(ctx, "ensure_worktree")
		err := s.ensureWorktree(ctx, worktreeSpec, laneDir, primaryWorktree)
		endWT()
		if err != nil {
			return err
		}
		if restoredFromPin != "" {
			// The recorded item base is spec.BaseSHA, so a pin that conflicts with it cannot be
			// this attempt's start: settlement would hold the lane as stale-base every time.
			if !s.replayPinOntoBase(ctx, primaryWorktree, restoredFromPin, spec.BaseSHA) && spec.DesignContinuationHead == "" {
				if ref, err := s.startOnBaseSavingPin(ctx, primaryWorktree, restoredFromPin, spec.BaseSHA); err != nil {
					return err
				} else if ref != "" && !classifyOnly {
					brief += fmt.Sprintf("\n## Earlier work saved\n\nThe last attempt's commits (tip %s) conflict with trunk %s, so this lane starts on trunk without them. They are saved at `%s`. Read them with `git log -p %s..%s` and redo the parts this item still needs.\n",
						shortSHA(restoredFromPin), shortSHA(spec.BaseSHA), ref, spec.BaseSHA, ref)
				}
			}
		}
	}
	if isNodeCheckout && spec.Node != nil {
		endWT := timeHandoffPhase(ctx, "ensure_node_worktree")
		err := s.ensureNodeWorktree(ctx, spec.ItemID, spec.Node.ID, worktree, baseSHA, recorded.AllowedPaths)
		endWT()
		if err != nil {
			return err
		}
	}
	endWrite := timeHandoffPhase(ctx, "stage_write")
	defer endWrite()
	// A conflict-answer continuation head pins the answer writer, not the check that
	// audits its commit. A stale copy on a pending check must not reset the candidate
	// back before the check reads HEAD (older pending work may predate the handoff clear).
	if spec.DesignContinuationHead != "" && !conflictCheckNode(spec) {
		if _, err := s.git(ctx, worktree, "reset", "--hard", spec.DesignContinuationHead); err != nil {
			return err
		}
	}
	poolCfg, err := settings.ReadPool(s.Root)
	if err != nil {
		return Externalf("reading shared dependency settings: %v", err)
	}
	if len(poolCfg.SharedDeps) > 0 {
		if err := reconcileSharedDependencies(ctx, s.Root, worktree, poolCfg.SharedDeps, s.GitEnv, s.LaneRoot); err != nil {
			return Externalf("reusing shared dependencies in %s: %v", worktree, err)
		}
	}
	if spec.Continue || spec.WorktreePrepared || spec.DesignContinuationHead != "" || spec.RestartResetTo != "" {
		if err := s.dedupWorktreeIfConfigured(ctx, worktree); err != nil {
			return err
		}
	}
	if actualHead, hErr := s.git(ctx, worktree, "rev-parse", "HEAD"); hErr == nil {
		actualHead = strings.TrimSpace(actualHead)
		if actualHead != "" && (actualHead != baseSHA || actualHead != itemBaseSHA) {
			trunkRef := s.trunkRef()
			if !strings.HasPrefix(trunkRef, "refs/") {
				trunkRef = "refs/heads/" + trunkRef
			}
			if onTrunk, tErr := containsCommit(ctx, worktree, actualHead, trunkRef); tErr == nil && onTrunk {
				// Advance baseSHA/itemBaseSHA forward to actualHead when the
				// worktree sits at a newer trunk commit, but never roll them
				// backward to an older commit (for example a reverted candidate
				// whose commit SHA was fast-forwarded onto trunk before revert).
				if behind, bErr := containsCommit(ctx, worktree, actualHead, baseSHA); bErr != nil || !behind {
					baseSHA = actualHead
				}
				if behind, bErr := containsCommit(ctx, worktree, actualHead, itemBaseSHA); bErr != nil || !behind {
					itemBaseSHA = actualHead
				}
			}
		}
	}
	fence := fenceText(recorded.AllowedPaths)
	var depNoticeIDs []string
	if classifyOnly {
		brief, err = s.classifyBrief(spec, recorded, values, requestWords, ideaWords, durableDir)
		if err != nil {
			return err
		}
	} else {
		guidance, err := itemGuidanceBrief(ctx, s.Store, spec.ItemID, worktree)
		if err != nil {
			return err
		}
		if guidance != "" {
			brief = guidance + "\n" + brief
		}
		seat := stagedSeat(recorded, spec)
		if isDesignItemStaged(recorded) && recorded.DesignDoc != "" && s.Store != "" {
			if seat == "design" || seat == "plan" {
				depSection, ids, depErr := depnotice.StageBriefSection(ctx, s.Store, recorded.DesignDoc)
				if depErr != nil {
					return depErr
				}
				if depSection != "" {
					brief += depSection
					depNoticeIDs = ids
				}
			}
		}
		if conflictCheckNode(spec) {
			if spec.checkInputs, err = s.conflictCheckInputs(ctx, spec, recorded, requestWords); err != nil {
				return err
			}
			head, err := s.git(ctx, target, "rev-parse", "HEAD")
			if err != nil {
				return err
			}
			spec.checkHeadSHA = strings.TrimSpace(head)
			spec.checkObjectorOnHead = s.objectorOnCandidate(ctx, target, spec.BlockConflict, spec.checkHeadSHA)
		}
		if candidateReviewNode(spec) {
			tree, err := s.git(ctx, target, "rev-parse", "HEAD^{tree}")
			if err != nil {
				return err
			}
			spec.candidateTree = strings.TrimSpace(tree)
		}
		// A read-only node's Workflow node section comes before the precomputed context, so the
		// node's task is read before the tree dump. Write nodes keep the order below.
		readOnlyNodeFirst := spec.Node != nil && spec.Node.Access == "read_only"
		if readOnlyNodeFirst {
			brief, err = s.workflowNodeBrief(spec, brief, true, fence)
			if err != nil {
				return err
			}
		}
		if s.ContextDAG && s.Root != "" {
			bundle := contextdag.SeatBundle(ctx, seat, contextdag.RouteInput{
				RepoRoot: s.Root, Title: recorded.Title, Body: recorded.Task + "\n" + string(requestWords),
				ExplicitTags: recorded.Topics, TouchedPaths: recorded.AllowedPaths, SourceDoc: recorded.DesignDoc,
				StorePath: s.Store,
			}, baseSHA, baseSHA)
			if bundle.Rendered != "" {
				brief += "\n## Precomputed context\n\n" + bundle.Rendered + "\n"
			}
		}
		if s.ContextDAG && (seat == "design" || seat == "plan") && s.Root != "" {
			if scoutSlice, _, sErr := contextdag.LoadScoutSliceForBrief(ctx, contextdag.NewStore(s.Root), spec.ItemID, baseSHA); sErr == nil && scoutSlice != "" {
				brief += "\n" + scoutSlice
			}
		}

		if seat == "design" || seat == "build" || seat == "tricky" {
			spike, err := spikeBriefForStage(ctx, s.Store, s.Root, spec.ItemID, spec.RunID, seat)
			if err != nil {
				return err
			}
			brief += spike
		}
		if !readOnlyNodeFirst {
			brief, err = s.workflowNodeBrief(spec, brief, true, fence)
			if err != nil {
				return err
			}
		}
		if spec.AllowsNoChange && spec.Node == nil && capability == run.EndingFooter {
			brief += "\n## No-change ending\n\n" + noChangeMarkerLine + "\nIf reproductions establish that the repository needs no change, leave the worktree clean at base and end your report with CAUSE:, EVIDENCE:, WHY_NO_CHANGE:, and RESULT: no_change.\n"
		}
		brief += ending
		if s.Store != "" {
			db, err := store.OpenRead(ctx, s.Store)
			if err != nil {
				return err
			}
			var gaps []item.RecordedSplitGap
			var splitInfo *item.SplitPartInfo
			err = db.ReadTx(ctx, func(r *store.Reader) error {
				var err error
				gaps, err = item.SplitGapsForSibling(r, spec.ItemID)
				if err != nil {
					return err
				}
				splitInfo, err = item.SplitPartContext(r, spec.ItemID)
				return err
			})
			db.Close()
			if err != nil {
				return err
			}
			brief += splitPartCarvingBrief(splitInfo)
			brief += splitGapsBrief(gaps)
		}
		brief += compactRouteHandoff(spec.SessionHandoff)
		if requestWords != nil {
			var ams []item.Amendment
			var reps map[string][]item.CriterionReplacement
			var lu []item.LeftUndoneEntry
			if db, err := store.OpenRead(ctx, s.Store); err == nil {
				err := db.ReadTx(ctx, func(r *store.Reader) error {
					var readErr error
					ams, readErr = item.Amendments(r, spec.ItemID)
					if readErr != nil {
						return readErr
					}
					reps, readErr = criterionReplacementsFor(r, spec.ItemID)
					if readErr != nil {
						return readErr
					}
					if stagedSeat(recorded, spec) == "verify" {
						lu, readErr = item.LeftUndoneEntries(r, spec.ItemID)
					}
					return readErr
				})
				db.Close()
				if err != nil {
					return err
				}
			} else {
				return err
			}
			if amendments := formatWorkerAmendmentBrief(ams, reps); amendments != "" {
				brief = amendments + "\n" + brief
			}
			brief += formatVerifierLeftUndoneBody(lu)
		}
	}
	if spec.BreakerTrigger != "" {
		section, err := s.breakerTriageBrief(ctx, spec, baseSHA)
		if err != nil {
			return err
		}
		brief += section
	}
	if spec.BreakerRetryBrief != "" {
		brief += "\n## Mechanic diagnosis for this one authorized retry\n\n" + quoteBriefLines(spec.BreakerRetryBrief) + "\n"
	}
	// Adapter preflight expects the byte-counted words to extend exactly to EOF.
	if ideaWords != nil {
		brief += fmt.Sprintf("\n## Saved idea words (verbatim; %d bytes)\n%s", len(ideaWords), ideaWords)
	}
	if requestWords != nil {
		brief += "\nThe saved request below is provenance. Where it conflicts with a recorded amendment or ruling, follow the effective instructions above.\n"
		brief += requestWordsSuffix(requestWords)
	}
	// The session id is resolved before the lane is written: it is the handle a killed run
	// is resumed from, and a lane with no session id is a run whose transcript nothing can
	// name. A dispatch that names none gets a session of its own (sessionIDFor), because the
	// id already in the lane belongs to whatever ran there last.
	sessionID, err := sessionIDFor(spec.SessionID)
	if err != nil {
		return err
	}
	type stagedFile struct {
		name string
		body string
	}
	stagedAccess := run.AccessWrite
	if spec.FilingRead || spec.BreakerTrigger != "" {
		stagedAccess = run.AccessReadOnly
	} else if spec.Node != nil && spec.Node.Access != "" {
		stagedAccess = spec.Node.Access
	} else if spec.SplitCall != nil || spec.RewriteCall != nil || spec.FilingRead || spec.RepeatedUnfixed != nil || stagedSeat(recorded, spec) == "triage" {
		stagedAccess = run.AccessReadOnly
	}
	files := []stagedFile{
		{BriefFile, brief},
		{FenceFile, fence},
		{AccessFile, stagedAccess + "\n"},
		{BaseSHAFile, baseSHA + "\n"},
		{ItemBaseSHAFile, itemBaseSHA + "\n"},
		{ItemFenceFile, fenceText(itemAllowed)},
		{SessionIDFile, sessionID + "\n"},
		{endingCapabilityFile, capability + "\n"},
		{braceLiteralsFile, strconv.Itoa(braceLiteralCount(brief)) + "\n"},
	}
	if s.ContextDAG {
		files = append(files, stagedFile{"context-metrics.json", mustJSON(contextdag.RunMetricsFromBrief(brief)) + "\n"})
	}
	// A design run (and a read-only plan run) may spawn only read-only scouts, pinned
	// to the scout seat's route; the adapters read this file and enforce it at spawn.
	if err := os.Remove(filepath.Join(metadataDir, "scout-fallback")); err != nil && !os.IsNotExist(err) {
		return Externalf("clearing %s: %v", filepath.Join(metadataDir, "scout-fallback"), err)
	}
	if sub, ok := policy.CompileSubagentPolicy(spec.Policy, stagedSeat(recorded, spec), stagedAccess); ok {
		files = append(files, stagedFile{policy.SubagentPolicyFile, string(policy.SubagentPolicyJSON(sub))})
	} else {
		// The lane is reused: an earlier design run's policy must not bind this run.
		path := filepath.Join(metadataDir, policy.SubagentPolicyFile)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return Externalf("clearing %s: %v", path, err)
		}
	}
	if requestWords != nil || spec.Node != nil && len(spec.Node.Outputs) > 0 || len(spec.LeftUndone) > 0 {
		contract := run.EndingValidation{}
		if spec.BlockConflict != nil || spec.RewriteCall != nil || len(spec.LeftUndone) > 0 {
			contract.OptionalDurableJSON = []string{amendmentStatementFile, rewriteSplitFile}
			if len(spec.LeftUndone) > 0 {
				contract.OptionalDurableJSON = append(contract.OptionalDurableJSON, leftUndoneAnswerFile)
			}
		}
		if requestWords != nil {
			err := s.readEndingCriteria(ctx, spec.ItemID, &contract)
			if err != nil {
				return err
			}
		}
		if spec.Node != nil {
			for name, kind := range spec.Node.Outputs {
				if kind == "json" {
					contract.JSONOutputs = append(contract.JSONOutputs, name)
				}
			}
			sort.Strings(contract.JSONOutputs)
		}
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(durableDir, run.EndingValidationFile), []byte(mustJSON(contract)), 0o644); err != nil {
			return err
		}
	}
	if spec.BlockConflict != nil {
		files = append(files, stagedFile{"conflict.json", mustJSON(spec.BlockConflict) + "\n"})
		// The conflict-answer worker is fenced to its worktree and durableDir, not .tillr/items.
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating the conflict record directory %s: %v", durableDir, err)
		}
		if err := os.WriteFile(filepath.Join(durableDir, "conflict.json"), []byte(mustJSON(spec.BlockConflict)+"\n"), 0o644); err != nil {
			return Externalf("writing conflict.json under %s: %v", durableDir, err)
		}
		if spec.BlockConflict.TriageVersion == "" && spec.BlockConflict.BodyRef == "" {
			files = append(files, stagedFile{"request-flaws.json", mustJSON(map[string]any{"flaws": item.RequestFlaws()}) + "\n"})
		}
	}
	for _, in := range spec.checkInputs {
		files = append(files, stagedFile{in[0], in[1]})
	}
	if spec.SplitCall != nil {
		files = append(files, stagedFile{"split-call.json", mustJSON(spec.SplitCall) + "\n"})
	}
	if spec.RewriteCall != nil {
		files = append(files,
			stagedFile{"rewrite-call.json", mustJSON(spec.RewriteCall) + "\n"},
			stagedFile{"request-flaws.json", mustJSON(map[string]any{"flaws": item.RequestFlaws()}) + "\n"},
		)
	}
	if spec.FilingRead {
		files = append(files,
			stagedFile{"request-flaws.json", mustJSON(map[string]any{"flaws": item.RequestFlaws()}) + "\n"},
		)
	}
	for _, name := range []string{TargetFile, PatchRefFile} {
		path := filepath.Join(laneDir, name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return Externalf("clearing %s: %v", path, err)
		}
	}
	if !spec.Continue && !isNodeCheckout && !spec.Isolated {
		if err := trunkgreen.Reset(laneDir); err != nil {
			return Externalf("resetting %s: %v", trunkgreen.FileName, err)
		}
		if stagedUnprovedBase && !IsTrunkFixer(spec.ItemID) && !spec.TrunkRepair && !IsRemoteSyncItem(spec.ItemID) && itemBaseSHA != "" {
			if err := trunkgreen.MarkStagedUnproved(laneDir, itemBaseSHA); err != nil {
				return Externalf("marking unproved base on %s: %v", spec.LaneID, err)
			}
		}
	}
	// The lane directory is one per lane and the lane is reused, so the three files there
	// describe the last run on it and nothing else. Each run gets its own copy under
	// <root>/.tillr/loop/<run-id>/ in the same breath, which is what makes the timeline's
	// "item 1 ran under item 2's brief" impossible: a reader asks the run directory, not the
	// lane's.
	conflictMarkers := ""
	if spec.Conflict != nil && strings.TrimSpace(spec.Conflict.Markers) != "" {
		conflictMarkers = spec.Conflict.Markers
	} else if strings.TrimSpace(spec.ConflictMarkers) != "" {
		conflictMarkers = spec.ConflictMarkers
	}
	if conflictMarkers != "" {
		// Keep source evidence out of the prompt: a whole conflicted blob may contain
		// placeholder-shaped code and can exceed both argv and model-context limits.
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating conflict evidence directory %s: %v", durableDir, err)
		}
		markerPath := filepath.Join(durableDir, "conflict-markers.txt")
		if err := os.WriteFile(markerPath, []byte(conflictMarkers), 0o644); err != nil {
			return Externalf("writing conflict evidence %s: %v", markerPath, err)
		}
	}
	if spec.Conflict != nil && strings.TrimSpace(spec.Conflict.CandidateDiff) != "" {
		if err := os.MkdirAll(durableDir, 0o755); err != nil {
			return Externalf("creating conflict evidence directory %s: %v", durableDir, err)
		}
		diffPath := filepath.Join(durableDir, "candidate.diff")
		if err := os.WriteFile(diffPath, []byte(spec.Conflict.CandidateDiff), 0o644); err != nil {
			return Externalf("writing candidate diff %s: %v", diffPath, err)
		}
	}
	for _, copyFile := range fixerCopies {
		if err := os.MkdirAll(filepath.Dir(copyFile.Path), 0o755); err != nil {
			return Externalf("creating fixer log directory %s: %v", filepath.Dir(copyFile.Path), err)
		}
		if err := os.WriteFile(copyFile.Path, copyFile.Body, 0o644); err != nil {
			return Externalf("writing fixer log %s: %v", copyFile.Path, err)
		}
	}
	for _, copyFile := range ciCopies {
		if err := os.MkdirAll(filepath.Dir(copyFile.Path), 0o755); err != nil {
			return Externalf("creating hosted CI log directory %s: %v", filepath.Dir(copyFile.Path), err)
		}
		if err := os.WriteFile(copyFile.Path, copyFile.Body, 0o644); err != nil {
			return Externalf("writing hosted CI log %s: %v", copyFile.Path, err)
		}
	}
	runDir := RunDir(s.Root, spec.RunID)
	for _, dir := range []string{metadataDir, runDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Externalf("creating the run's directory %s: %v", dir, err)
		}
		for _, file := range files {
			path := filepath.Join(dir, file.name)
			if err := os.WriteFile(path, []byte(file.body), 0o644); err != nil {
				return Externalf("writing %s: %v", path, err)
			}
		}
	}
	if err := clearStaleLandingOffer(durableDir, runDir, baseSHA); err != nil {
		return Externalf("clearing stale landing offer for %s: %v", spec.RunID, err)
	}
	if len(depNoticeIDs) > 0 {
		if err := depnotice.MarkDelivered(ctx, s.Store, depNoticeIDs, spec.RunID); err != nil {
			return err
		}
	}
	if s.Store != "" {
		nowFn := s.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		recordStageWorkingMethodDeliveries(ctx, s.Store, spec.RunID, spec.ItemID, methodSel, nowFn())
	}
	if err := s.indexLaneDir(ctx, spec.LaneID, spec.ItemID, laneDir, now()); err != nil {
		return err
	}
	return nil
}

func (s *LaneStager) indexLaneDir(ctx context.Context, laneID, itemID, path string, at time.Time) error {
	if s.Store == "" {
		return nil
	}
	st, err := store.Open(ctx, s.Store, true)
	if err != nil {
		return fmt.Errorf("indexing staged lane %s: %w", laneID, err)
	}
	defer st.Close()
	if err := st.WriteTx(ctx, func(tx *store.Tx) error {
		return lanepool.UpsertLaneDir(tx, lanepool.LaneDir{LaneID: laneID, ItemID: itemID, Path: path, State: "active", UpdatedAt: at})
	}); err != nil {
		return fmt.Errorf("indexing staged lane %s: %w", laneID, err)
	}
	return nil
}

// readItem answers one item's staged fields. The store is opened read-only: staging reads
// the board and writes only the lane directory, so it holds no write lock a run would wait
// on.
func (s *LaneStager) readItem(ctx context.Context, itemID string) (stagedItem, error) {
	return readStagedItem(ctx, s.Store, s.Root, itemID)
}

// ensureWorktree makes the lane's worktree the run is confined to, from the base sha.
//
// A lane is reused across ticks, so this is a reset and not a create, and a lane can hold
// any of four things: a working tree at the base (a reset is a no-op), a commit nobody
// landed (refused by name, because a candidate is a commit and resetting a lane deletes the
// only copy of work the loop has not judged), files no commit carries (cleared, because a
// file is not a candidate), or a registration whose directory is gone (pruned, because a
// registration is not work at all).
//
// Clearing before adding is what makes the second and later ticks possible at all.
// `git worktree add` refuses a directory that already exists, so a leftover untracked file
// or a crashed run's registration would fail every tick after it, or leak its files into
// the next run's tree. It also refuses a branch a live worktree has checked out, which the
// branch scoping leaves as this lane's own directory moved aside; that one is refused by
// name rather than left to git's `fatal:` line (refuseBranchHeld).
func markLaneEphemeral(laneDir string) {
	ephemeraltag.MarkNoBackup(laneDir)
	if parent := filepath.Dir(filepath.Clean(laneDir)); filepath.Base(parent) == ".pool-lanes" {
		ephemeraltag.MarkNoBackup(parent)
	}
}

func (s *LaneStager) restoreCollectedWorktree(ctx context.Context, spec StageSpec, laneDir, worktree string) error {
	if isPoolLaneName(spec.LaneID) || spec.ItemID == "" {
		return nil
	}
	if _, err := os.Stat(worktree); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	pinnedSHA, err := s.restoreSourcePin(ctx, spec)
	if err != nil {
		return err
	}
	start := pinnedSHA
	if pinnedSHA == "" {
		// Proved dropped: nothing is restored from the pin. The worktree is created cleanly at
		// the kept head when one is set, otherwise at the spec's base, so the primary worktree
		// exists on disk for the workflow node that continues here. No pin replay applies.
		start = spec.BaseSHA
		if spec.KeptHeadSHA != "" {
			start = spec.KeptHeadSHA
		}
		if start == "" {
			return nil
		}
	}
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return err
	}
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		return err
	}
	markLaneEphemeral(laneDir)
	branch := LaneBranch(s.LaneRoot, spec.LaneID)
	if err := s.clearWorktree(ctx, worktree); err != nil {
		return err
	}
	var addErr error
	if err := withWorktreeRegistryLock(ctx, s.Root, func() error {
		_, addErr = s.git(ctx, s.Root, "worktree", "add", "--force", "-B", branch, worktree, start)
		return addErr
	}); err != nil {
		if addErr != nil {
			return s.clearFailedAdd(ctx, worktree, addErr)
		}
		return err
	}
	if pinnedSHA != "" {
		s.replayPinOntoBase(ctx, worktree, pinnedSHA, spec.BaseSHA)
	}
	return nil
}

// replayPinOntoBase moves a worktree rebuilt from the item pin onto the attempt's recorded
// base when the pin does not descend from it. The pin is the last candidate the lane held,
// and a trunk commit can land between that candidate and the attempt that continues it
// (measured 2026-11-28: the pin sat on the trunk commit just before the recorded base, and the
// gate then refused the pair every pass). It returns false when the replay does not apply, and
// leaves the worktree on the pin: a fresh attempt then starts on the base (startOnBaseSavingPin),
// and for a continued attempt the gate guard (replayOffBaseCandidate) routes or holds it by name.
func (s *LaneStager) replayPinOntoBase(ctx context.Context, worktree, pinned, base string) bool {
	if base == "" || base == pinned {
		return true
	}
	if _, err := s.git(ctx, worktree, "merge-base", "--is-ancestor", base, pinned); err == nil {
		return true
	}
	fork, err := s.git(ctx, worktree, "merge-base", base, pinned)
	fork = strings.TrimSpace(fork)
	if err != nil || fork == "" {
		return false
	}
	if _, err := s.git(ctx, worktree, "rebase", "--onto", base, fork); err != nil {
		_, _ = s.git(ctx, worktree, "rebase", "--abort")
		_, _ = s.git(ctx, worktree, "reset", "-q", "--hard", pinned)
		return false
	}
	return true
}

// startOnBaseSavingPin saves the pinned commit at refs/tillr/preserved/lane-tip-<pin> and moves
// the worktree to base. It returns "" and leaves the worktree on the pin when the save cannot be
// read back, so the work is never dropped.
func (s *LaneStager) startOnBaseSavingPin(ctx context.Context, worktree, pinned, base string) (string, error) {
	ref := preservedPrefix + "lane-tip-" + pinned
	_, _ = s.git(ctx, worktree, "update-ref", ref, pinned, strings.Repeat("0", 40))
	if got, err := s.git(ctx, worktree, "rev-parse", "--verify", ref+"^{commit}"); err != nil || strings.TrimSpace(got) != pinned {
		return "", ctx.Err()
	}
	if _, err := s.git(ctx, worktree, "reset", "-q", "--hard", base); err != nil {
		return "", Externalf("starting lane on base %s after saving %s: %v", shortSHA(base), ref, err)
	}
	return ref, nil
}

func (s *LaneStager) ensureNodeWorktree(ctx context.Context, itemID, nodeID, worktree, baseSHA string, allowedPaths []string) error {
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		return Externalf("creating node directory %s: %v", filepath.Dir(worktree), err)
	}
	wtCfg, err := settings.ReadWorktrees(s.Root)
	if err != nil {
		return Externalf("reading worktree settings: %v", err)
	}
	branch := nodeLaneBranch(laneRootScope(s.LaneRoot), itemID, nodeID)
	if _, err := os.Stat(filepath.Join(worktree, ".git")); err == nil {
		if wtCfg.DedupEnabled() {
			if _, uErr := lanepool.UnshareWorktree(worktree); uErr != nil {
				return Externalf("unsharing node worktree %s: %v", worktree, uErr)
			}
		}
		if err := s.reconcileSparseCheckout(ctx, worktree, wtCfg, allowedPaths); err != nil {
			return err
		}
		if _, err := s.git(ctx, worktree, "checkout", "-f", "-B", branch, baseSHA); err == nil {
			if _, cleanErr := s.git(ctx, worktree, "clean", "-fdx"); cleanErr != nil {
				return cleanErr
			}
			return s.dedupWorktreeWithConfig(ctx, worktree, wtCfg)
		}
		if err := os.RemoveAll(worktree); err != nil {
			return Externalf("removing stale node worktree %s: %v", worktree, err)
		}
	}
	_, _ = s.git(ctx, s.Root, "worktree", "prune")
	if _, err := s.git(ctx, s.Root, "worktree", "add", "--no-checkout", "-f", "-B", branch, worktree, baseSHA); err != nil {
		return Externalf("staging node worktree %s at %s: %v", worktree, baseSHA, err)
	}
	if err := s.reconcileSparseCheckout(ctx, worktree, wtCfg, allowedPaths); err != nil {
		return err
	}
	if _, err := s.git(ctx, worktree, "checkout", "--force", "HEAD"); err != nil {
		return Externalf("checking out node worktree %s at %s: %v", worktree, baseSHA, err)
	}
	return s.dedupWorktreeWithConfig(ctx, worktree, wtCfg)
}

// recoverableInterruptedDirtyWorktree reports whether an uncovered dirty worktree
// belongs to a lane whose latest prior run was interrupted (such as exit -1 or an
// edit-stale cancellation) and has no live worker process, so staging can reset/clean
// it instead of wedging the item on lane-holds-uncommitted-work.
func (s *LaneStager) dirtyLaneActivelyOwned(ctx context.Context, spec StageSpec, laneDir, worktree string) (bool, error) {
	if spec.LaneID == "" {
		return false, nil
	}
	checker := LiveChildProcessChecker(s.Store, func(error) {})
	if checker(laneDir) || checker(worktree) {
		return true, nil
	}
	if s.Store == "" {
		return false, nil
	}
	db, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var active bool
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		hasLanes, err := tableExists(r, "lanes")
		if err != nil || !hasLanes {
			return err
		}
		if err := r.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM lanes WHERE lane_id = ? AND state = ? AND COALESCE(run_id, '') <> ?)`,
			spec.LaneID, run.LaneStateLeased, spec.RunID,
		).Scan(&active); err != nil || active {
			return err
		}
		hasRuns, err := tableExists(r, "runs")
		if err != nil || !hasRuns {
			return err
		}
		return r.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM runs WHERE lane_id = ? AND run_id <> ? AND state IN (?, ?))`,
			spec.LaneID, spec.RunID, run.StateRunning, run.StatePaused,
		).Scan(&active)
	})
	return active, err
}

func (s *LaneStager) recoverableInterruptedDirtyWorktree(ctx context.Context, spec StageSpec, laneDir, worktree string) (bool, error) {
	active, err := s.dirtyLaneActivelyOwned(ctx, spec, laneDir, worktree)
	if err != nil || active || s.Store == "" || spec.LaneID == "" {
		return false, err
	}
	db, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return false, err
	}
	defer db.Close()
	var recoverable bool
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		hasRuns, err := tableExists(r, "runs")
		if err != nil || !hasRuns {
			return err
		}
		var priorRunID, state, endCause string
		var exitCode sql.NullInt64
		err = r.QueryRow(
			`SELECT run_id, state, exit_code, COALESCE(end_cause, '')
			 FROM runs
			 WHERE lane_id = ? AND run_id <> ?
			 ORDER BY COALESCE(finished_at, 0) DESC, COALESCE(started_at, 0) DESC, rowid DESC
			 LIMIT 1`,
			spec.LaneID, spec.RunID,
		).Scan(&priorRunID, &state, &exitCode, &endCause)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if (exitCode.Valid && exitCode.Int64 == -1) ||
			state == run.StateInterrupted ||
			endCause == run.EndSignal ||
			endCause == run.EndInterrupted ||
			endCause == run.EndLeaseReclaimed {
			recoverable = true
			return nil
		}
		hasEvents, err := tableExists(r, "events")
		if err != nil || !hasEvents {
			return err
		}
		return r.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM events WHERE object_type = 'run' AND object_id = ? AND kind IN (?, 'drain.orphaned'))`,
			priorRunID, loopOrphanedKind,
		).Scan(&recoverable)
	})
	return recoverable, err
}

func (s *LaneStager) ensureWorktree(ctx context.Context, spec StageSpec, laneDir, worktree string) error {
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return err
	}
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		return Externalf("creating the lane directory %s: %v", laneDir, err)
	}
	markLaneEphemeral(laneDir)
	// Any existing worktree is checked, whatever its head: reuse and clearing both delete
	// untracked and modified files, so uncovered ones are refused before either runs.
	if _, err := os.Stat(filepath.Join(worktree, ".git")); err == nil {
		lanepool.CleanUntrackedNoBackup(ctx, s.git, worktree)
		status, err := s.git(ctx, worktree, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return err
		}
		if strings.TrimSpace(status) != "" {
			active, err := s.dirtyLaneActivelyOwned(ctx, spec, laneDir, worktree)
			if err != nil {
				return err
			}
			if active {
				first := strings.TrimSpace(strings.Split(strings.TrimSpace(status), "\n")[0])
				return laneRefusalf(spec.LaneID, ReasonLaneUncommittedWork, "wait for the active worker or reclaim its lease deliberately", "lane %s is actively owned and holds uncommitted work (%s)", spec.LaneID, first)
			}
			covered, err := s.preservedLaneDirtyCovered(ctx, spec.LaneID, worktree, spec.BaseSHA)
			if err != nil {
				return err
			}
			if !covered {
				recoverable, err := s.recoverableInterruptedDirtyWorktree(ctx, spec, laneDir, worktree)
				if err != nil {
					return err
				}
				if !recoverable {
					first := strings.TrimSpace(strings.Split(strings.TrimSpace(status), "\n")[0])
					return laneRefusalf(spec.LaneID, ReasonLaneUncommittedWork, "commit or remove the files, or reset the lane deliberately", "lane %s holds uncommitted work (%s)", spec.LaneID, first)
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	endRefuse := timeHandoffPhase(ctx, "refuse_unlanded_commit")
	if err := s.refuseUnlandedCommit(ctx, spec, worktree); err != nil {
		endRefuse()
		return err
	}
	endRefuse()
	if err := s.refuseStaleBlockedByBase(ctx, spec); err != nil {
		return err
	}
	branch := LaneBranch(s.LaneRoot, spec.LaneID)
	// The branch is scoped by the lane root, so the holder of it is never a lane in another
	// root — but it can be this lane's own directory moved aside, and `worktree add -B`
	// answers that with a `fatal:` line that names no lane. The check runs before the
	// clearing so a refusal leaves the lane's previous worktree alone; one held at this
	// lane's own path is the registration we can reuse in place without touching the
	// worktree registry or taking land.lock.
	endList := timeHandoffPhase(ctx, "list_worktrees")
	worktrees, err := listWorktrees(ctx, s.Root)
	endList()
	if err != nil {
		return err
	}
	var existing *Worktree
	for i := range worktrees {
		wt := &worktrees[i]
		if wt.Branch == "refs/heads/"+branch && !samePath(wt.Path, worktree) {
			return refuseBranchHeld(spec.LaneID, s.LaneRoot, branch, wt.Path)
		}
		if samePath(wt.Path, worktree) && !wt.Prunable {
			existing = wt
		}
	}
	if existing != nil {
		endReuse := timeHandoffPhase(ctx, "reuse_worktree")
		reused := s.tryReuseWorktree(ctx, worktree, branch, spec.BaseSHA, *existing, spec.AllowedPaths)
		endReuse()
		if reused {
			return nil
		}
	}
	wtCfg, err := settings.ReadWorktrees(s.Root)
	if err != nil {
		return Externalf("reading worktree settings: %v", err)
	}
	endClear := timeHandoffPhase(ctx, "clear_worktree")
	if err := s.clearWorktree(ctx, worktree); err != nil {
		endClear()
		return err
	}
	endClear()
	var addErr error
	err = withWorktreeRegistryLock(ctx, s.Root, func() error {
		endAdd := timeHandoffPhase(ctx, "worktree_add")
		_, addErr = s.git(ctx, s.Root, "worktree", "add", "--no-checkout", "--force", "-B", branch, worktree, spec.BaseSHA)
		endAdd()
		return addErr
	})
	if err == nil {
		if scErr := s.reconcileSparseCheckout(ctx, worktree, wtCfg, spec.AllowedPaths); scErr != nil {
			return s.clearFailedAdd(ctx, worktree, scErr)
		}
		endCheckout := timeHandoffPhase(ctx, "worktree_checkout")
		_, addErr = s.git(ctx, worktree, "checkout", "--force", "HEAD")
		endCheckout()
		err = addErr
	}
	if err != nil {
		if addErr != nil {
			return s.clearFailedAdd(ctx, worktree, addErr)
		}
		return err
	}
	return s.dedupWorktreeWithConfig(ctx, worktree, wtCfg)
}

// clearFailedAdd runs after a `git worktree add` answered addErr and its registry lock was
// released. A killed or cancelled add leaves its registration locked "initializing", which
// git neither removes nor prunes, so the lane would sit with a lock no live process holds
// until some later staging happened to clear it. The lock is released and the half-made
// worktree removed now, on a context the failure did not cancel; a registration a live
// process holds, or one locked on purpose, is left alone. It answers addErr.
func (s *LaneStager) clearFailedAdd(ctx context.Context, worktree string, addErr error) error {
	if addErr == nil {
		return nil
	}
	cleanup := context.WithoutCancel(ctx)
	_ = s.clearWorktree(cleanup, worktree)
	return addErr
}

type blockerLanding struct {
	blocker string
	sha     string
}

func readLandedBlockedBySHAs(ctx context.Context, storePath, itemID string) ([]blockerLanding, error) {
	if storePath == "" || itemID == "" {
		return nil, nil
	}
	var landings []blockerLanding
	st, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	err = st.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&exists); err != nil || !exists {
			return err
		}
		rows, err := r.Query(`SELECT e.blocked_by
			FROM item_edges e
			JOIN items i ON i.item_id = e.blocked_by
			WHERE e.item_id = ?
			  AND COALESCE(NULLIF(e.kind, ''), ?) = ?
			  AND i.state = ?
			ORDER BY e.blocked_by`,
			itemID, item.EdgeKindBlockedBy, item.EdgeKindBlockedBy, drainmodel.StateLanded)
		if err != nil {
			return err
		}
		var blockers []string
		for rows.Next() {
			var b string
			if err := rows.Scan(&b); err != nil {
				rows.Close()
				return err
			}
			blockers = append(blockers, b)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, b := range blockers {
			var sha, ref string
			qErr := r.QueryRow(`SELECT l.trunk_after, COALESCE(json_extract(e.payload, '$.base_ref'), '')
				FROM landings l LEFT JOIN events e ON e.seq=l.event_seq AND e.kind='land.landing'
				WHERE l.item_id=? AND l.result='landed' AND COALESCE(json_extract(e.payload, '$.base_ref'), '') NOT LIKE 'refs/heads/patch/%'
				ORDER BY l.event_seq DESC, l.rowid DESC LIMIT 1`, b).Scan(&sha, &ref)
			if qErr == sql.ErrNoRows {
				continue
			}
			if qErr != nil {
				return qErr
			}
			if sha == "" || strings.HasPrefix(ref, "refs/heads/patch/") {
				continue
			}
			if resolved, rErr := heavy.RewriteResolve(r, sha); rErr != nil {
				return rErr
			} else if resolved != "" {
				sha = resolved
			}
			landings = append(landings, blockerLanding{blocker: b, sha: sha})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return landings, nil
}

// refuseStaleBlockedByBase refuses to stage or reset a lane worktree onto a base SHA
// that predates any already-landed blocked_by dependency's trunk landing commit.
func (s *LaneStager) refuseStaleBlockedByBase(ctx context.Context, spec StageSpec) error {
	if s.Store == "" || s.Root == "" || spec.ItemID == "" || spec.BaseSHA == "" {
		return nil
	}
	landings, err := readLandedBlockedBySHAs(ctx, s.Store, spec.ItemID)
	if err != nil {
		return err
	}
	for _, l := range landings {
		if !lanepool.IsFullHexSHA(l.sha) || l.sha == spec.BaseSHA {
			continue
		}
		if ahead, aErr := containsCommit(ctx, s.Root, spec.BaseSHA, l.sha); aErr == nil && ahead {
			return laneRefusalf(spec.LaneID, ReasonStaleBase, "re-stage onto at least "+shortSHA(l.sha), "lane %s base %s predates landed dependency %s (%s)", spec.LaneID, shortSHA(spec.BaseSHA), l.blocker, shortSHA(l.sha))
		}
	}
	return nil
}

// tryReuseWorktree resets an already-registered lane worktree in place without
// mutating .git/worktrees or acquiring land.lock. It returns false when the
// directory is missing, not a linked worktree, or cannot be reset cleanly, so
// the caller falls back to a full registry-locked recreate.
func (s *LaneStager) tryReuseWorktree(ctx context.Context, worktree, branch, baseSHA string, existing Worktree, allowedPaths []string) bool {
	info, err := os.Stat(filepath.Join(worktree, ".git"))
	if err != nil || info.IsDir() {
		return false
	}
	gitDirOut, err := s.git(ctx, worktree, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return false
	}
	gitDir := strings.TrimSpace(gitDirOut)
	// A locked registration is never reused in place: the recreate below releases an
	// abandoned "initializing" lock (or refuses a live or deliberate one), where a reuse
	// would carry the lock into the run.
	if _, err := os.Stat(filepath.Join(gitDir, "locked")); err == nil {
		return false
	}
	wtCfg, _ := settings.ReadWorktrees(s.Root)
	inProgress := worktreeInProgress(gitDir)
	if !inProgress && existing.Branch == "refs/heads/"+branch && existing.Head == baseSHA {
		status, err := s.git(ctx, worktree, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
		if err == nil && strings.TrimSpace(status) == "" {
			if scErr := s.reconcileSparseCheckout(ctx, worktree, wtCfg, allowedPaths); scErr != nil {
				return false
			}
			if dErr := s.dedupWorktreeWithConfig(ctx, worktree, wtCfg); dErr != nil {
				return false
			}
			return true
		}
	}
	if wtCfg.DedupEnabled() {
		if _, uErr := lanepool.UnshareWorktree(worktree); uErr != nil {
			return false
		}
	}
	if inProgress {
		for _, sub := range [][]string{{"merge", "--abort"}, {"rebase", "--abort"}, {"cherry-pick", "--abort"}, {"revert", "--abort"}} {
			_, _ = s.git(ctx, worktree, sub...)
		}
	}
	if scErr := s.reconcileSparseCheckout(ctx, worktree, wtCfg, allowedPaths); scErr != nil {
		return false
	}
	if _, err := s.git(ctx, worktree, "checkout", "--force", "-B", branch, baseSHA); err != nil {
		if cleanErr := s.cleanWorktreeForReuse(ctx, worktree); cleanErr != nil {
			return false
		}
		if _, err := s.git(ctx, worktree, "checkout", "--force", "-B", branch, baseSHA); err != nil {
			return false
		}
	}
	if err := s.cleanWorktreeForReuse(ctx, worktree); err != nil {
		return false
	}
	if dErr := s.dedupWorktreeWithConfig(ctx, worktree, wtCfg); dErr != nil {
		return false
	}
	return true
}

func (s *LaneStager) reconcileSparseCheckout(ctx context.Context, worktree string, wtCfg settings.Worktrees, allowedPaths []string) error {
	if len(wtCfg.SparseExclude) > 0 && !lanepool.ScopeTouchesExcluded(allowedPaths, wtCfg.SparseExclude) {
		if err := lanepool.ApplySparseCheckout(ctx, worktree, wtCfg.SparseExclude, s.GitEnv); err != nil {
			return Externalf("applying sparse-checkout in %s: %v", worktree, err)
		}
		return nil
	}
	if err := lanepool.DisableSparseCheckout(ctx, worktree, s.GitEnv); err != nil {
		return Externalf("disabling sparse-checkout in %s: %v", worktree, err)
	}
	return nil
}

func (s *LaneStager) dedupWorktreeIfConfigured(ctx context.Context, worktree string) error {
	wtCfg, err := settings.ReadWorktrees(s.Root)
	if err != nil {
		return Externalf("reading worktree settings: %v", err)
	}
	return s.dedupWorktreeWithConfig(ctx, worktree, wtCfg)
}

func (s *LaneStager) dedupWorktreeWithConfig(ctx context.Context, worktree string, wtCfg settings.Worktrees) error {
	if !wtCfg.DedupEnabled() {
		return nil
	}
	if _, err := lanepool.DedupWorktree(ctx, worktree, lanepool.DedupOptions{
		Mode:     wtCfg.EffectiveDedupMode(),
		MinBytes: wtCfg.EffectiveDedupMinBytes(),
		Patterns: wtCfg.DedupPatterns,
		CacheDir: lanepool.BlobCacheDir(s.LaneRoot, worktree),
		GitEnv:   s.GitEnv,
	}); err != nil {
		return Externalf("deduplicating worktree %s: %v", worktree, err)
	}
	return nil
}

func (s *LaneStager) cleanWorktreeForReuse(ctx context.Context, worktree string) error {
	poolCfg, _ := settings.ReadPool(s.Root)
	if len(poolCfg.PreservePaths) > 0 {
		if err := lanepool.SelectiveClean(ctx, worktree, poolCfg.PreservePaths, s.GitEnv); err != nil {
			return err
		}
	} else {
		if _, err := s.git(ctx, worktree, "clean", "-fd"); err != nil {
			return err
		}
	}
	if len(poolCfg.DepsSyncCmd) > 0 {
		stateFile := filepath.Join(filepath.Dir(worktree), ".slot-sync-state.json")
		scratchDir, _ := settings.ResolveScratchDir(s.Root, os.Getenv)
		syncEnv := lanepool.SharedCacheEnv(subprocenv.Tool(nil).Build(), scratchDir, s.LaneRoot, "")
		if _, _, err := lanepool.SyncDeps(ctx, worktree, stateFile, poolCfg.PreservePaths, poolCfg.Lockfiles, poolCfg.DepsSyncCmd, syncEnv); err != nil {
			return err
		}
	}
	return nil
}

// refuseUnlandedCommit refuses a lane that holds a commit neither the base nor trunk nor a
// run pin (refs/tillr/runs/<run_id>) contains. It reads
// the worktree's HEAD where the worktree can be read and the lane's own branch always: a lane
// whose directory was deleted still holds its commit on that branch, and that commit is the
// only copy of work nobody has judged.
//
// The selected base may be older than the idle lane's HEAD when lane_base is green.
// A commit contained in trunk is safe to reset: its work is already retained there,
// even when the green pointer has not caught up. Unlanded commits remain refused.
func (s *LaneStager) refuseUnlandedCommit(ctx context.Context, spec StageSpec, worktree string) error {
	candidates := []string{}
	worktreeExists := false
	if head, err := s.git(ctx, worktree, "rev-parse", "HEAD"); err == nil {
		worktreeExists = true
		candidates = append(candidates, strings.TrimSpace(head))
	}
	if branch, err := s.git(ctx, s.Root, "rev-parse", "--verify", "--quiet", "refs/heads/"+LaneBranch(s.LaneRoot, spec.LaneID)); err == nil {
		candidates = append(candidates, strings.TrimSpace(branch))
	}
	seen := map[string]bool{}
	for _, sha := range candidates {
		if sha == "" || sha == spec.BaseSHA {
			continue
		}
		contained, err := containsCommit(ctx, s.Root, sha, spec.BaseSHA)
		if err != nil {
			return err
		}
		if !contained {
			contained, err = containsCommit(ctx, s.Root, sha, s.trunkRef())
			if err != nil {
				return err
			}
		}
		if contained {
			continue
		}
		// A commit a run pin contains, or a recorded landing names, is a copy: the pin
		// is the candidate's retention and the item restages it from there, or its
		// change is already on the trunk. Resetting the copy loses nothing.
		if seen[sha] {
			continue
		}
		seen[sha] = true
		if worktreeExists {
			status, statusErr := s.git(ctx, worktree, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
			if statusErr != nil {
				return statusErr
			}
			covered := false
			if strings.TrimSpace(status) != "" {
				covered, err = s.preservedLaneDirtyCovered(ctx, spec.LaneID, worktree, spec.BaseSHA)
				if err != nil {
					return err
				}
			}
			if strings.TrimSpace(status) != "" && !covered {
				recoverable, err := s.recoverableInterruptedDirtyWorktree(ctx, spec, filepath.Join(s.LaneRoot, spec.LaneID), worktree)
				if err != nil {
					return err
				}
				if !recoverable {
					first := strings.TrimSpace(strings.Split(strings.TrimSpace(status), "\n")[0])
					return laneRefusalf(spec.LaneID, ReasonLaneUncommittedWork,
						"commit or remove the files, or reset the lane deliberately",
						"lane %s holds uncommitted work (%s)", spec.LaneID, first)
				}
			}
		}
		clearable, err := s.clearableLaneCopy(ctx, spec.LaneID, spec.ItemID, sha, "")
		if err != nil {
			return err
		}
		if clearable {
			continue
		}
		return unlandedLaneRefusal(spec.LaneID, sha, spec.BaseSHA)
	}
	return nil
}

// clearWorktree removes a lane's previous worktree and its registration, so the `worktree
// add` that follows creates one instead of colliding with it.
//
// Nothing here is a failure to report: a directory that is not a registered worktree answers
// `worktree remove` with "not a working tree", and that is exactly the state this call is
// for. What the caller has already refused is the one thing this must not touch — a commit
// nobody landed — so what is left to delete is a registration, a clean tree, and files no
// commit carries.
func (s *LaneStager) clearWorktree(ctx context.Context, worktree string) error {
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return err
	}
	if info, err := os.Lstat(worktree); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(worktree); err != nil && !os.IsNotExist(err) {
			return Externalf("clearing symlink %s: %v", worktree, err)
		}
		return nil
	}
	var batch string
	if err := withWorktreeRegistryLock(ctx, s.Root, func() error {
		if err := releaseAbandonedRegistration(ctx, s.Root, worktree); err != nil {
			return err
		}
		var err error
		batch, err = scratchclean.StageRemoval(s.LaneRoot, worktree)
		if errors.Is(err, syscall.EXDEV) {
			_, _ = s.git(ctx, s.Root, "worktree", "remove", "--force", worktree)
			if err := scratchclean.RemoveAllForce(worktree); err != nil {
				return Externalf("clearing the lane's worktree %s: %v", worktree, err)
			}
			batch, err = "", nil
		}
		if err != nil {
			return err
		}
		_, err = s.git(ctx, s.Root, "worktree", "prune")
		return err
	}); err != nil {
		if batch != "" {
			if s.RemovalReaper != nil {
				s.RemovalReaper.Notify(s.LaneRoot)
				return err
			}
			return errors.Join(err, scratchclean.RemoveAllForce(batch))
		}
		return err
	}
	if batch == "" {
		return nil
	}
	if s.RemovalReaper != nil {
		s.RemovalReaper.Notify(s.LaneRoot)
		return nil
	}
	return scratchclean.RemoveAllForce(batch)
}

// git runs one git command in a directory and answers its stdout. A failure is reported with
// git's own stderr, because "a git command failed" is not a diagnostic an operator can act
// on at 3am.
// objectorOnCandidate reports whether the conflict's objector_head_sha is an ancestor of the
// candidate head the check audits. Only then is objector_head_sha..HEAD a valid diff.
func (s *LaneStager) objectorOnCandidate(ctx context.Context, dir string, c *item.Conflict, head string) bool {
	if c == nil || c.ObjectorHeadSHA == "" || head == "" {
		return false
	}
	_, err := s.git(ctx, dir, "merge-base", "--is-ancestor", c.ObjectorHeadSHA, head)
	return err == nil
}

func (s *LaneStager) git(ctx context.Context, dir string, args ...string) (string, error) {
	if err := requireLaneWorktreeGit(dir, s.LaneRoot, args); err != nil {
		return "", err
	}
	if out, err, handled := boundaryPkg.RevParseFast(dir, args...); handled {
		if err != nil {
			return "", Externalf("git %s in %s: %v", strings.Join(args, " "), dir, err)
		}
		return out, nil
	}
	gitBin := "git"
	if resolved, err := lookPathInEnv("git", s.GitEnv); err == nil {
		gitBin = resolved
	}
	cmd := exec.CommandContext(ctx, gitBin, append([]string{"-C", dir}, args...)...)
	subprocenv.Git(nil, laneCeilingDir(s.LaneRoot)).WithMergeRaw(s.GitEnv...).Apply(cmd)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", Externalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// stagedSeat answers the seat that a staged run acts on.
// repeatedUnfixedApplies reports whether the repeated-unfixed escalation brief governs this
// step. The escalation rides on the decision, so a later workflow node (a build node with
// write access) carries it too; that node builds, and is not asked to diagnose.
func repeatedUnfixedApplies(spec StageSpec) bool {
	return spec.RepeatedUnfixed != nil && (spec.Node == nil || spec.Node.Seat == "design")
}

// requestTaskSeat answers the seat that picks a filed request's task text. The judge of a
// promoted request reads the item's own seat, as the landing review does, so its brief
// carries the same promoted task as the design turn rather than the unpromoted request.
func requestTaskSeat(recorded stagedItem, spec StageSpec) string {
	if spec.PromotedRequestJudge && recorded.Seat != "" {
		return recorded.Seat
	}
	return stagedSeat(recorded, spec)
}

func stagedSeat(recorded stagedItem, spec StageSpec) string {
	if spec.BreakerTrigger != "" {
		return item.SeatMechanic
	}
	if spec.FilingRead {
		return item.SeatScout
	}
	if spec.BlockConflict != nil || spec.SplitCall != nil || spec.RewriteCall != nil || len(spec.LeftUndone) > 0 || repeatedUnfixedApplies(spec) {
		return "design"
	}
	if spec.Node != nil {
		return spec.Node.Seat
	}
	if recorded.Seat == "" {
		return "build"
	}
	return recorded.Seat
}

// briefValuesFor answers the placeholder values for one item and one dispatch.
//
// Every value is either read from the item or is a fact about this run. Where the item
// carries nothing for a section — no settled decisions, no facts, no method, no verification
// command — the brief says exactly that instead of inventing content: a section that reads as
// the driver's knowledge when nobody read the tree is a lie the model would act on. Those
// four are stated as absences by design; the values a launch cannot honestly lack (the
// item's id and title, its criteria, its fence, the base sha) are refused.
//
// The four absent values are refused as ItemContentError and not as infrastructure: an item
// with no title will have no title on every retry, so staging it again learns nothing and
// backing the whole queue off for it stalls work that is fine. The loop holds that one
// item; see loop.go.
const trunkRepairBriefRule = "Trunk-repair task rule: `OBSTACLE: trunk` is forbidden (a red or unproved base is the work; leave unrelated red tests untouched). Commit every passing fix that leaves the trunk better and list any remaining, moved, already-passing, or other-cause named tests in `REMAINING-TESTS:` in your report instead of stopping to dispute stale task prose or partial failures. `OBSTACLE: definition` is allowed only as a last resort when zero named tests can be fixed without contradicting a settled design ruling or making an unsettled product-behavior choice."

const trunkRepairVerifyRule = `## Trunk-repair partial-pass acceptance rule

This item is a trunk-repair task. Pass the candidate (mark criteria done) when all of the following hold:
1. Every test the commit fixes or touches passes (verified by your own targeted runs, not the worker's account).
2. The commit fixes a non-empty subset of the task's failing tests (or proves all named tests already pass).
3. No regression or standing repository guard (such as TestArchitecture, pack-sync, format, or fast checks) fails.
4. Every unmet named test from the task statement is accounted for in the builder report's ` + "`REMAINING-TESTS:`" + ` section with status (` + "`still-failing`" + `, ` + "`already-passing`" + `, ` + "`moved`" + `, or ` + "`other-cause`" + `) and one line of evidence (never silently dropped).`

func briefSection(body, heading, nextHeading string) (string, bool) {
	startMarker := "\n## " + heading + "\n"
	start := strings.Index(body, startMarker)
	if start < 0 {
		return "", false
	}
	start += len(startMarker)
	end := strings.Index(body[start:], "\n## "+nextHeading+"\n")
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(body[start : start+end]), true
}

func replaceBriefSection(body, heading, nextHeading, replacement string) string {
	startMarker := "\n## " + heading + "\n"
	start := strings.Index(body, startMarker)
	if start < 0 {
		return body
	}
	end := len(body)
	if nextHeading != "" {
		at := strings.Index(body[start+len(startMarker):], "\n## "+nextHeading+"\n")
		if at < 0 {
			return body
		}
		end = start + len(startMarker) + at
	}
	return body[:start] + startMarker + "\n" + strings.TrimSpace(replacement) + "\n\n" + body[end:]
}

func splitCallReadOnlyBrief(brief, durableDir string) string {
	brief = replaceBriefSection(brief, "Scope and boundaries", "Seats", `This run is read-only. Inspect only the repository source and the context carried in this brief. Do not edit the target worktree, create a commit, modify git refs, or write the store.

Do not touch denied paths:

`+OutOfFence(durableDir))
	brief = replaceBriefSection(brief, "Method", "Verification commands", `Inspect the donor and the carried criteria, then produce exactly one split statement or a no-split answer. Repository edits, commits, test fixes, and progress claims are out of scope. Run only read-only commands needed to assess the answer and write deliverables only in the scratch directory named above.`)
	brief = replaceBriefSection(brief, "Verification commands", "Report shape", `Validate the answer against the carried split contract before ending: a split statement must be valid and cover every required criterion, while a no-split answer must carry the literal SPLIT-ANSWER and REASON lines. No repository test or build is required for this read-only assessment.`)

	report := ""
	if old, ok := briefSection(brief, "Report shape", "Stop conditions"); ok {
		if start := strings.Index(old, "The only other ending is an **obstacle**:"); start >= 0 {
			if end := strings.Index(old[start:], "These are not obstacles"); end >= 0 {
				report = strings.TrimSpace(old[start : start+end])
			}
		}
	}
	if report == "" {
		report = "If a fact this run cannot change prevents the answer, report one applicable OBSTACLE kind with its required evidence."
	}
	brief = replaceBriefSection(brief, "Report shape", "Stop conditions", `The goal of this run is one valid split-call answer in the report or declared scratch output. No repository commit is required or expected, and the target worktree must remain unchanged.

`+report+`

On success, end with one concise optional VERIFIED line and then RESULT: done. For an obstacle, give the obstacle and its required fields, then end with RESULT: blocked. RESULT: done means the split answer was delivered; it does not mean a commit exists.`)
	return replaceBriefSection(brief, "Stop conditions", "", `There is no stop condition other than the delivered split answer or an obstacle named in Report shape.`)
}

func briefValuesFor(recorded stagedItem, spec StageSpec, target, targetKind, baseSHA, durableDir string, at time.Time) (briefValues, error) {
	if recorded.ItemID == "" {
		return nil, Usagef("staging %s: the store holds no item %q, and a brief is about one item", spec.RunID, spec.ItemID)
	}
	triage := spec.BlockConflict != nil && spec.BlockConflict.TriageVersion != ""
	if recorded.Title == "" && !triage {
		return nil, ItemContentf(recorded.ItemID, "title", "item %s carries no title, so the brief has no statement of the outcome wanted: add a title to the item and dispatch it again", recorded.ItemID)
	}
	if len(recorded.Criteria) == 0 && !triage {
		return nil, ItemContentf(recorded.ItemID, "criteria", "item %s carries no criteria, and design §3 makes an item without one undispatachable: a brief's criteria are what a verdict judges. Add a criterion and dispatch it again", recorded.ItemID)
	}
	// The template numbers its first criterion ("1. {{CRITERION_1}}"), so the value is the
	// first criterion's "[criterion_id] text" followed by the rest already numbered: an item
	// with four criteria renders four numbered lines and one with one renders one. The ID is
	// the exact slug `left_undone` and $TILLR_PROGRESS_FILE accept.
	criteria := "None stored: the request needs criteria before it can be built."
	judged := recorded.Criteria
	var deferredNote string
	if spec.PromotedRequestJudge && len(judged) > 0 {
		// The promoted judge is scoped like the landing review: c5+ apply to the follow-on
		// slices, so they are named as deferred rather than judged on this design turn.
		kept := judged[:0:0]
		var deferred []docintake.Criterion
		for _, c := range judged {
			active, out := docintake.ScopePromotedRequestCriteria([]docintake.Criterion{{CriterionID: c.CriterionID, Text: c.Text}})
			if len(active) > 0 {
				kept = append(kept, c)
			} else {
				deferred = append(deferred, out...)
			}
		}
		if len(kept) > 0 {
			judged = kept
			deferredNote = docintake.FormatDeferredRequestCriteria(deferred)
		}
	}
	if len(judged) > 0 {
		criteria = fmt.Sprintf("[%s] %s", judged[0].CriterionID, judged[0].Text)
		for i, c := range judged[1:] {
			criteria += fmt.Sprintf("\n%d. [%s] %s", i+2, c.CriterionID, c.Text)
		}
		criteria += deferredNote
	}
	requestCriteria := criteria
	task := taskSection(recorded)
	facts := "None carried: staging read no code facts for this item, so nothing here is evidence about the tree. Read the relevant paths yourself before editing."
	settled := "None recorded: this item names no settled decision, so this brief settles nothing. Where this brief is wrong about the tree, name the `definition` obstacle with its evidence instead of inventing a mechanism."
	if spec.Conflict != nil {
		task = conflictTask(recorded, *spec.Conflict, spec.Continue)
		facts = conflictFacts(*spec.Conflict, durableDir)
		settled = "This is the one conflict-fix run the item is allowed. The squash conflict is a fact about the moved trunk, not a verdict about the candidate, so do not redesign the item and do not treat the conflict as a failed attempt. Resolve the conflict and commit the resolution."
	}
	if IsTrunkFixer(recorded.ItemID) && spec.Conflict == nil {
		settled = "This is a trunk fixer the loop filed for a red check: its criterion is the whole brief. A `trunk` obstacle is not open to it, since repairing the trunk is its work. " + GeneratedRepairRule + "\n\n" + trunkRepairBriefRule
	} else if (spec.TrunkRepair || recorded.TrunkRepair) && spec.Conflict == nil && spec.BlockConflict == nil && spec.SplitCall == nil && spec.RewriteCall == nil {
		settled = trunkRepairBriefRule
	}
	if IsDefectItem(recorded.ItemID) && spec.Conflict == nil {
		settled = "This is a tooling-defect item the loop filed for a tool another item's worker could not use: its criterion, with the evidence it quotes, is the whole brief. " + GeneratedRepairRule
	}
	if IsFlakyRepairItem(recorded.ItemID) && spec.Conflict == nil {
		settled = "This is a flaky-check repair item the loop filed for a disabled check: its criterion, with the contradicting episode evidence it quotes, is the whole brief. " + GeneratedRepairRule
	}
	if IsRemoteSyncItem(recorded.ItemID) && spec.Conflict == nil {
		settled = "This is an express remote-sync conflict repair item the loop filed for a rebase conflict onto the moved remote: its criterion and the conflict context in Facts are the whole brief. Resolve the conflict with one linear commit atop the staged base (zero merge parents) while leaving every non-conflicting path identical to the mechanical three-way merge. A `trunk` obstacle is not open to it. " + GeneratedRepairRule
	}
	if spec.BlockConflict != nil {
		c := spec.BlockConflict
		task = fmt.Sprintf("Answer conflict %s raised by run %s against %s. Your brief is the complete conflict record at %s. Read it before editing. Amend only that item's block; do not implement the original work.", c.ConflictID, c.RunID, c.BodyRef, filepath.Join(durableDir, "conflict.json"))
		criteria = "The document's item block is amended to answer the recorded conflict. Leave its directive and item identity intact."
		settled = "This run acts on the design seat. A commit that passes the gate and lands is your answer, whatever it changes, and returns the original work to its own seat; a commit the gate refuses comes back to the design seat to fix. To object without a commit, end your report with a line `" + DesignNextActorField + ": build` when the block stands as written and the worker should build it, or `" + DesignNextActorField + ": owner` when only the owner can rule; a report that commits nothing and names no next actor, even one of blocked, comes back to the design seat to state it."
		if c.TriageVersion != "" {
			task = triageTask(recorded)
			criteria = requestCriteria
			settled = "Document-fed workflow prerequisite: an item needs a document block before it is built. This is its one triage run for this request version."
		}
		if c.TriageVersion == "" && c.BodyRef == "" {
			// A filed request has no item block, and the design seat must never add one.
			task = obstacleBriefTask(*c, filepath.Join(durableDir, "conflict.json"), durableDir)
			criteria = "The recorded conflict is answered with amendment-statement.json, split-statement.json, NO-AMENDMENT: <reason>, or OBSTACLE: owner (editing docs/ only when a design decision is missing or changes). No item block is added, edited or removed."
			settled = strings.Replace(settled, "when the block stands as written", "when the request stands as written", 1) + "\n\n" + obstacleBriefSettled(durableDir)
			if spec.ObstacleAmendmentFacts != "" {
				// The stored facts replace the placeholder: appending to "None carried:" would make the
				// later FACTS merges treat the value as empty and drop the stored criteria.
				facts = spec.ObstacleAmendmentFacts
			}
		} else if c.TriageVersion == "" && len(recorded.AllowedPaths) > 1 {
			task = fmt.Sprintf("Answer conflict %s raised by run %s against %s. Your brief is the complete conflict record at %s. Read it before editing. Amend the item's block, or the design document under docs/ that the conflict names, so it answers the conflict; do not implement the original work.", c.ConflictID, c.RunID, c.BodyRef, filepath.Join(durableDir, "conflict.json"))
			criteria = "The item's block or the named design document is amended to answer the recorded conflict. Leave the block's directive and item identity intact."
		}
		question := " Settlement preserves that question and those options in a numbered Vantage question beneath the item's block, gated like a design ruling."
		if c.BodyRef == "" {
			question = ""
		}
		settled += " For a real owner decision, state the question as a sentence ending in a question mark and give at least two bulleted or numbered alternatives under an Options heading in the report." + question + " A stale lane base is a staging fault, not an owner decision; report the missing base fact without inventing options."
	}
	if spec.SplitCall != nil {
		task = splitCallBriefTask(*spec.SplitCall, durableDir)
		criteria = splitCallBriefCriteria(recorded)
		facts = splitCallBriefFacts(*spec.SplitCall, spec.SplitCallWords, spec.SplitCallFindings)
		if spec.SplitCallProposal != "" {
			facts += "\n\n" + spec.SplitCallProposal
		}
		settled = splitCallBriefSettled(durableDir)
		if spec.SplitCallWords != "" {
			task += "\n\n" + splitCallAmendmentTask(durableDir)
			if addFacts := splitCallAmendmentFacts(item.RequestFlaws(), spec.SplitCallAmendments); addFacts != "" {
				facts += "\n\n" + addFacts
			}
			settled += "\n\n" + splitCallAmendmentSettled(durableDir)
		}
	}
	if spec.RewriteCall != nil && spec.RewriteCallBrief != nil {
		bctx := *spec.RewriteCallBrief
		bctx.DurableDir = durableDir
		task = rewriteBriefTask(bctx)
		criteria = rewriteBriefCriteria(bctx.Criteria)
		facts = rewriteBriefFacts(bctx)
		settled = rewriteBriefSettled(durableDir)
	}
	if spec.FilingRead {
		outDir := spec.FilingReadOutDir
		if outDir == "" {
			outDir = durableDir
		}
		task = filingReadBriefTask(outDir)
		criteria = filingReadBriefCriteria(spec.FilingReadCriteria)
		facts = filingReadBriefFacts(item.RequestFlaws(), spec.FilingReadAllowed)
		settled = filingReadBriefSettled()
	}
	if spec.LeftUndoneBrief != nil {
		lctx := *spec.LeftUndoneBrief
		lctx.DurableDir = durableDir
		task = leftUndoneBriefTask(lctx)
		criteria = leftUndoneBriefCriteria(lctx.Criteria)
		facts = leftUndoneBriefFacts(lctx)
		settled = leftUndoneBriefSettled(durableDir)
	}
	if spec.RepeatedUnfixedBrief != nil {
		rctx := *spec.RepeatedUnfixedBrief
		rctx.DurableDir = durableDir
		task = repeatedUnfixedBriefTask(rctx)
		criteria = repeatedUnfixedBriefCriteria(rctx.Criteria)
		facts = repeatedUnfixedBriefFacts(rctx)
		settled = repeatedUnfixedBriefSettled(durableDir)
	}
	seat := stagedSeat(recorded, spec)
	if carriesDesignDocumentRule(seat) {
		settled += "\n\n" + DesignDocumentRule
		if recorded.FiledRequest {
			settled += "\n\n" + FiledRequestFlawRule
		}
	}
	if carriesDesignDecisionRule(seat) {
		settled += "\n\n" + DesignDecisionRule
	}
	if carriesDesignProvenanceRule(seat) {
		settled += "\n\n" + DesignProvenanceRule
	}
	if carriesDesignOpenQuestionRule(seat) {
		settled += "\n\n" + DesignOpenQuestionRule
	}
	if carriesDesignCompanionPlanRule(seat) {
		settled += "\n\n" + DesignCompanionPlanRule
	}
	if carriesPlanCompanionSchemaRule(seat) {
		settled += "\n\n" + PlanCompanionSchemaRule
	}
	if seat == "design" {
		if spec.BlockConflict != nil && spec.BlockConflict.TriageVersion == "" {
			settled += "\n\n" + policy.ConflictDesignTriage + "\n\n" + policy.ConflictDesignEarlyLanding
		} else if spec.Node == nil || spec.Node.Access == "write" {
			settled += "\n\n" + policy.DesignActivitySplit
		}
	}
	// The order matters: it is the order a brace pair is attributed in, and the item's own
	// fields come first so the record — not the run — is what a refusal names. TASK carries
	// the body reference, and the title it repeats is attributed through TITLE above it.
	return briefValues{
		{Placeholder: "ITEM_ID", Text: recorded.ItemID, Field: "item_id"},
		{Placeholder: "TITLE", Text: recorded.Title, Field: "title"},
		{Placeholder: "TASK", Text: task, Field: taskField(recorded)},
		{Placeholder: "CRITERION_1", Text: criteria, Field: "criteria"},
		{Placeholder: "RUN_ID", Text: spec.RunID},
		{Placeholder: "BACKEND", Text: spec.Backend},
		{Placeholder: "SEAT_LINES", Text: seatLines(spec.Policy)},
		{Placeholder: "BASE_SHA", Text: baseSHA},
		{Placeholder: "TARGET", Text: target},
		{Placeholder: "TARGET_KIND", Text: targetKind},
		{Placeholder: "DATE", Text: at.Format("2006-01-02")},
		// The unit travels with the number, because the brief says "none" for a run with no
		// wall: "Timeout: 0 seconds" would read as a wall that fires immediately, and
		// appending the unit in the template would print "none seconds" (design D-RW1).
		{Placeholder: "TIMEOUT_SECONDS", Text: wallWords(spec.TimeoutMS)},
		{Placeholder: "OUT_OF_FENCE_PATHS", Text: OutOfFence(durableDir)},
		{Placeholder: "LEFT_UNDONE_RULE", Text: leftUndoneRuleFor(recorded.FiledRequest)},
		{Placeholder: "SETTLED", Text: settled},
		{Placeholder: "FACTS", Text: facts},
		{Placeholder: "METHOD", Text: "The item states no method. Change what the work needs, and nothing else; write the failing reproduction first where this repository's rules require one."},
		{Placeholder: "VERIFICATION", Text: "None recorded: this item carries no verification command of its own. Run targeted checks for the change."},
	}, nil
}

// stageEvidence stages the run's evidence snapshot ($TILLR_EVIDENCE_FILE) in durableDir
// (D-ER4) and rewrites an ungranted whole-suite verification line (D-ER7). On an initial
// dispatch it also appends the trust contract and digest to the FACTS value; on a resumed
// turn it returns the digest for the caller to place ahead of the returned work. Staging
// the evidence never stops a run: a failure leaves the brief without it.
func (s *LaneStager) stageEvidence(ctx context.Context, spec StageSpec, baseSHA, durableDir string, values briefValues) string {
	granted := false
	if s.Store != "" {
		matches, _ := filepath.Glob(filepath.Join(s.Store, "suite-grants", spec.RunID, "*.json"))
		granted = len(matches) > 0
	}
	for i := range values {
		if values[i].Placeholder == "VERIFICATION" {
			values[i].Text = evidencebrief.RewriteVerification(values[i].Text, granted)
		}
	}
	if spec.SplitCall != nil || spec.BlockConflict != nil || spec.RewriteCall != nil || spec.FilingRead || spec.RepeatedUnfixed != nil || s.Root == "" {
		return ""
	}
	root := ""
	if common, err := s.git(ctx, s.Root, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		root = filepath.Join(strings.TrimSpace(common), "tillr-gate", "evidence")
	}
	snap, err := evidencebrief.Stage(root, baseSHA, durableDir)
	if err != nil {
		return ""
	}
	digest := evidencebrief.Digest(snap)
	if spec.Continue || spec.Returned != nil {
		return digest
	}
	for i := range values {
		if values[i].Placeholder == "FACTS" {
			if strings.HasPrefix(values[i].Text, "None carried:") {
				values[i].Text = digest
			} else {
				values[i].Text = strings.TrimRight(values[i].Text, "\n") + "\n\n" + digest
			}
		}
	}
	return ""
}

// reconcileSharedDependencies reuses configured dependency directories in one lane worktree
// through the lane's git environment; the reconcile rules live in internal/sharedlanedeps.
func reconcileSharedDependencies(ctx context.Context, root, worktree string, deps []settings.SharedDependency, gitEnv []string, laneRoot string) error {
	return sharedlanedeps.Reconcile(ctx, root, worktree, deps, func(ctx context.Context, dir string, args ...string) (string, error) {
		return sharedDependencyGit(ctx, dir, gitEnv, laneRoot, args...)
	})
}

func sharedDependencyGit(ctx context.Context, worktree string, gitEnv []string, laneRoot string, args ...string) (string, error) {
	gitBin := "git"
	if resolved, err := lookPathInEnv("git", gitEnv); err == nil {
		gitBin = resolved
	}
	cmd := exec.CommandContext(ctx, gitBin, append([]string{"-C", worktree}, args...)...)
	subprocenv.Git(nil, laneCeilingDir(laneRoot)).WithMergeRaw(gitEnv...).Apply(cmd)
	out, err := cmd.Output()
	return string(out), err
}

// rebasedOfferBase returns the trunk base a landing offer records when that base
// is newer than the item's base: already-landed trunk commits between the two are
// not part of the item's work, so a judge brief names the rebased base instead of
// the item base and the judged diff excludes them. The offer is read from the
// candidate's durable directories (in order); an offer whose base is not a strict
// descendant of itemBase, not on trunk, or not an ancestor of the offered commit
// is ignored and itemBase is returned. An offer with no offered commit is ignored
// the same way: without a commit there is no offered work to judge against the base.
func (s *LaneStager) rebasedOfferBase(ctx context.Context, itemBase string, dirs ...string) string {
	itemBase = strings.TrimSpace(itemBase)
	if itemBase == "" || s.Root == "" {
		return itemBase
	}
	trunk, err := s.git(ctx, s.Root, "rev-parse", "--verify", s.trunkRef()+"^{commit}")
	if err != nil {
		return itemBase
	}
	trunk = strings.TrimSpace(trunk)
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, landingOfferFile))
		if err != nil {
			continue
		}
		var offer landingOffer
		if err := json.Unmarshal(raw, &offer); err != nil {
			continue
		}
		base := strings.TrimSpace(offer.Base)
		if base == "" || base == itemBase {
			continue
		}
		newer, nErr := containsCommit(ctx, s.Root, itemBase, base)
		onTrunk, tErr := containsCommit(ctx, s.Root, base, trunk)
		if nErr != nil || tErr != nil || !newer || !onTrunk {
			continue
		}
		offered := strings.TrimSpace(offer.Commit)
		if offered == "" {
			continue
		}
		inOffer, oErr := containsCommit(ctx, s.Root, base, offered)
		if oErr != nil || !inOffer {
			continue
		}
		return base
	}
	return itemBase
}

// offerDirsFor lists the durable directories a judge staging reads a landing offer
// from: the staged run's own, then the run it continues.
func offerDirsFor(laneDir string, spec StageSpec, durableDir string) []string {
	dirs := []string{durableDir}
	if spec.PreviousRunID != "" {
		dirs = append(dirs, run.DurableDir(laneDir, spec.PreviousRunID))
	}
	return dirs
}

// PinVerdictKind says what the build-attempt stale-donor proof decided about the item pin
// refs/tillr/items/<item_id> (docs/design/invalidate-stale-donor-on-trunk-update.md, D-ISD3).
type PinVerdictKind int

const (
	// PinVerdictUnset is the zero value: no verdict was handed in, so the stager reads the
	// pin itself, after the build-attempt scope gate and the two-probe inspection.
	PinVerdictUnset PinVerdictKind = iota
	// PinVerdictAbsent: the pin was proved not to exist; nothing is restored from it.
	PinVerdictAbsent
	// PinVerdictDropped: the pin was proved stale and deleted; the lane starts at the base.
	PinVerdictDropped
	// PinVerdictKeep: the pin holds the proved commit P, which is restored by SHA.
	PinVerdictKeep
	// PinVerdictExempt: the decision is outside the stale-donor scope; the stager keeps its
	// existing itemPinRef resolution and runs no staleness probe.
	PinVerdictExempt
)

// PinVerdict is the pin verdict a StageSpec carries. Only PinVerdictKeep uses SHA, the proved
// commit P.
type PinVerdict struct {
	Kind PinVerdictKind
	SHA  string
}

// inScope reports whether the verdict is one the phase-1 proof decided: such a verdict is
// acted on as handed in and never re-probes the pin ref.
func (v PinVerdict) inScope() bool {
	return v.Kind == PinVerdictAbsent || v.Kind == PinVerdictDropped || v.Kind == PinVerdictKeep
}

// errItemPinAbsent is the cause of a missing item pin under an absent verdict.
var errItemPinAbsent = errors.New("no item pin ref recorded")

// outsideBuildAttemptScope is the build-attempt scope gate shared by the Decision and the
// StageSpec forms: a dispatch that is a raised conflict's design work, a continued design
// session, a split, rewrite or filing-read call, a left_undone candidate, or an available
// operator retry runs no stale-donor proof (D-ISD1, D-JL38).
func outsideBuildAttemptScope(blockConflict, designContinuation, splitCall, rewriteCall, filingRead, leftUndone bool, retry *RetryCandidate) bool {
	return blockConflict || designContinuation || splitCall || rewriteCall || filingRead || leftUndone || retryOperatorAvailable(retry)
}

// retryOperatorAvailable reports an available candidate an explicit operator retry asked for.
func retryOperatorAvailable(c *RetryCandidate) bool {
	return c != nil && c.Available && c.Origin == internalplanner.RetryOriginOperator
}

// StageSpecOutOfScope applies the build-attempt scope gate to a staged dispatch's own fields.
func StageSpecOutOfScope(spec StageSpec) bool {
	return outsideBuildAttemptScope(spec.BlockConflict != nil, spec.DesignContinuationHead != "", spec.SplitCall != nil,
		spec.RewriteCall != nil, spec.FilingRead, len(spec.LeftUndone) > 0, spec.RetryCandidate)
}

// nonRetryOutOfScope applies the build-attempt scope gate to a planner decision without its
// retry candidate, so the retry origin is checked only for an in-scope decision.
func nonRetryOutOfScope(d Decision) bool {
	return outsideBuildAttemptScope(d.BlockConflict != nil, d.DesignContinuationFrom != "", d.SplitCall != nil,
		d.RewriteCall != nil, d.FilingRead, len(d.LeftUndone) > 0 || d.LeftUndoneCandidate != nil, nil)
}

// DecisionOutOfScope applies the same build-attempt scope gate to a planner decision.
func DecisionOutOfScope(d Decision) bool {
	return outsideBuildAttemptScope(d.BlockConflict != nil, d.DesignContinuationFrom != "", d.SplitCall != nil,
		d.RewriteCall != nil, d.FilingRead, len(d.LeftUndone) > 0 || d.LeftUndoneCandidate != nil, d.RetryCandidate)
}

// checkRetryOrigin refuses an available retry candidate that no call site classified. The
// planner stamps every candidate it builds, so an empty Origin is a defect, never a default.
func checkRetryOrigin(c *RetryCandidate) error {
	if c != nil && c.Available && c.Origin == "" {
		return Usagef("retry candidate for run %s is available but has no origin: it must be %q or %q", c.RunID, internalplanner.RetryOriginOperator, internalplanner.RetryOriginAutomatic)
	}
	return nil
}

// itemPinInspection is the two-probe reading of refs/tillr/items/<item_id>. Existence is an
// exact ref-name match from git for-each-ref; resolution is a separate ^{commit} probe.
// A pin that exists but does not resolve to a commit is an error, never an absent pin.
func (s *LaneStager) itemPinInspection(ctx context.Context, itemID string) (exists bool, sha string, err error) {
	exists, _, sha, err = inspectItemPin(ctx, s.git, s.Root, itemID)
	return exists, sha, err
}

// inspectItemPin is itemPinInspection over any git runner. It also returns the object the pin
// names, which a guarded deletion passes as the expected old value.
func inspectItemPin(ctx context.Context, git func(context.Context, string, ...string) (string, error), root, itemID string) (exists bool, object, sha string, err error) {
	ref := itemPinRef(itemID)
	out, err := git(ctx, root, "for-each-ref", "--format=%(refname)%00%(objectname)", ref)
	if err != nil {
		return false, "", "", fmt.Errorf("reading item pin %s: %w", ref, err)
	}
	for _, line := range strings.Split(out, "\n") {
		name, oid, ok := strings.Cut(strings.TrimRight(line, "\r"), "\x00")
		if ok && name == ref {
			object = strings.TrimSpace(oid)
			break
		}
	}
	if object == "" {
		return false, "", "", nil
	}
	commit, err := git(ctx, root, "rev-parse", "--verify", "--quiet", object+"^{commit}")
	if err != nil {
		return true, object, "", fmt.Errorf("item pin %s at %s does not resolve to a commit: %w", ref, object, err)
	}
	sha = strings.TrimSpace(commit)
	if sha == "" {
		return true, object, "", fmt.Errorf("item pin %s at %s does not resolve to a commit", ref, object)
	}
	return true, object, sha, nil
}

// effectivePinVerdict normalizes the spec's pin verdict before any change. An unset verdict
// outside the scope gate becomes exempt. An unset verdict inside it has its pin read now, so
// an unreadable pin is returned before the stager creates or moves anything. Returned errors
// are wrapped, and nothing is mutated on this path.
func (s *LaneStager) effectivePinVerdict(ctx context.Context, spec StageSpec) (PinVerdict, error) {
	v := spec.PinVerdict
	// The non-retry scope gate and an explicit exemption run before the retry origin check, so an
	// out-of-scope spec is exempt whatever its retry candidate holds (D-ISD1, D-ISD3).
	if v.Kind == PinVerdictExempt || outsideBuildAttemptScope(spec.BlockConflict != nil, spec.DesignContinuationHead != "",
		spec.SplitCall != nil, spec.RewriteCall != nil, spec.FilingRead, len(spec.LeftUndone) > 0, nil) {
		return PinVerdict{Kind: PinVerdictExempt}, nil
	}
	if err := checkRetryOrigin(spec.RetryCandidate); err != nil {
		return PinVerdict{}, err
	}
	switch v.Kind {
	case PinVerdictKeep:
		if v.SHA == "" {
			return PinVerdict{}, Usagef("keep pin verdict for %s names no commit", spec.ItemID)
		}
		return v, nil
	case PinVerdictAbsent, PinVerdictDropped, PinVerdictExempt:
		return v, nil
	}
	if StageSpecOutOfScope(spec) {
		return PinVerdict{Kind: PinVerdictExempt}, nil
	}
	exists, pinSHA, err := s.itemPinInspection(ctx, spec.ItemID)
	if err != nil {
		return PinVerdict{}, fmt.Errorf("checking item pin for %s before staging: %w", spec.ItemID, err)
	}
	if !exists {
		return PinVerdict{Kind: PinVerdictAbsent}, nil
	}
	if s.Store == "" || spec.BaseSHA == "" {
		return v, nil
	}
	return s.proveNoVerdictPin(ctx, spec, pinSHA)
}

// proveNoVerdictPin proves an in-scope no-verdict pin read-only before any worktree change: the
// pin is dropped when it predates spec.BaseSHA, and kept as P otherwise. Lookup and ancestry
// errors are wrapped and returned.
func (s *LaneStager) proveNoVerdictPin(ctx context.Context, spec StageSpec, pinSHA string) (PinVerdict, error) {
	st, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return PinVerdict{}, fmt.Errorf("proving item pin of %s: opening store: %w", spec.ItemID, err)
	}
	defer st.Close()
	base, err := s.git(ctx, s.Root, "merge-base", spec.BaseSHA, pinSHA)
	if err != nil {
		return PinVerdict{}, fmt.Errorf("proving item pin %s of %s against %s: merge-base: %w", pinSHA, spec.ItemID, spec.BaseSHA, err)
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return PinVerdict{}, fmt.Errorf("proving item pin %s of %s: no merge-base with %s", pinSHA, spec.ItemID, spec.BaseSHA)
	}
	var stale bool
	err = st.ReadTx(ctx, func(r *store.Reader) error {
		var e error
		stale, e = lanepool.DonorPredatesTrunkUpdate(ctx, r, s.Root, base, pinSHA, spec.BaseSHA, spec.ItemID)
		return e
	})
	if err != nil {
		return PinVerdict{}, fmt.Errorf("proving item pin %s of %s on base %s: %w", pinSHA, spec.ItemID, spec.BaseSHA, err)
	}
	if stale {
		return PinVerdict{Kind: PinVerdictDropped}, nil
	}
	return PinVerdict{Kind: PinVerdictKeep, SHA: pinSHA}, nil
}

// restoreSourcePin is the commit a collected non-pool lane is rebuilt from under the spec's
// verdict. An in-scope verdict is acted on as handed in and never re-probes the pin ref:
// absent is the missing-pin error, dropped restores nothing (""), and keep restores P. An
// exempt or unset verdict keeps the existing itemPinRef resolution (rev-parse) unchanged.
func (s *LaneStager) restoreSourcePin(ctx context.Context, spec StageSpec) (string, error) {
	ref := itemPinRef(spec.ItemID)
	switch spec.PinVerdict.Kind {
	case PinVerdictAbsent:
		// An absent pin is a normal state (the drain deletes an unfinished item's pin once trunk
		// holds its commit), so a continued main-repository lane starts clean like dropped, at
		// the kept head or else at the base. The missing-pin error stays when there is no commit
		// to start from and when the lane delivers to a fork (D-ISD3, Test 13).
		if spec.ForkLane || (spec.KeptHeadSHA == "" && spec.BaseSHA == "") {
			return "", fmt.Errorf("missing item branch pin %s: %w", ref, errItemPinAbsent)
		}
		return "", nil
	case PinVerdictDropped:
		return "", nil
	case PinVerdictKeep:
		return spec.PinVerdict.SHA, nil
	}
	pinned, err := s.git(ctx, s.Root, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("missing item branch pin %s: %w", ref, err)
	}
	sha := strings.TrimSpace(pinned)
	if sha == "" {
		return "", fmt.Errorf("missing item branch pin %s: resolves to no commit", ref)
	}
	return sha, nil
}

// carriedProof is the phase-1 answer for the carried heads a build attempt would stage
// (docs/design/invalidate-stale-donor-on-trunk-update.md, D-ISD3 surface 4 and D-ISD4). It
// records only heads that lanepool.DonorPredatesTrunkUpdate proved stale, keyed by commit.
type carriedProof struct {
	stale map[string]bool
	// inScope is set when phase 1 ran the proof; an out-of-scope decision is exempt.
	inScope bool
	// mainSHA is the trunk commit the proof was taken against.
	mainSHA string
	// pin is the item pin verdict: absent, dropped (stale, to be deleted) or keep P.
	pin PinVerdict
	// pinObject is the object the pin named when it was read, the guard for its deletion.
	pinObject string
	// laneStale is set when the lane worktree's HEAD is a proved stale donor (reset in phase 2).
	laneStale bool
}

// isStale reports whether head was proved stale. An empty head is never proved.
func (p carriedProof) isStale(head string) bool {
	return head != "" && p.stale[head]
}

// anyStale reports whether phase 1 proved any carried head stale.
func (p carriedProof) anyStale() bool {
	return len(p.stale) > 0
}

// carriedDonor is one carried head with the base it was committed on.
type carriedDonor struct {
	label string
	base  string
	head  string
	// mergeBase proves the head against its merge-base with trunk, for an answered conflict whose
	// recorded take-in is empty.
	mergeBase bool
}

// proveCarriedHeads is phase 1 of the build-attempt proof. It performs lookups only, and
// returns any lookup or ancestry error before the caller changes a head, pin or lane. A
// decision outside the build-attempt scope gate, or one with an available operator retry
// (D-JL38), is exempt: it runs no proof and gets an empty answer.
func (l *Loop) proveCarriedHeads(ctx context.Context, d Decision, mainSHA string) (carriedProof, error) {
	proof := carriedProof{stale: map[string]bool{}}
	if l.cfg.Root == "" || l.cfg.Store == "" || mainSHA == "" || DecisionOutOfScope(d) {
		return proof, nil
	}
	proof.inScope = true
	proof.mainSHA = mainSHA
	var donors []carriedDonor
	if d.ConflictID != "" && d.BlockConflict == nil {
		conflict, ok, err := l.conflictForItem(ctx, d.ItemID)
		if err != nil {
			return proof, fmt.Errorf("prove carried heads of %s: reading answered conflict: %w", d.ItemID, err)
		}
		if ok {
			if conflict.ObjectorHeadSHA != "" {
				donors = append(donors, carriedDonor{"objector head", conflict.LastTakeInSHA, conflict.ObjectorHeadSHA, conflict.LastTakeInSHA == ""})
			}
			if conflict.DesignBranchHeadSHA != "" {
				donors = append(donors, carriedDonor{"design branch head", conflict.LastTakeInSHA, conflict.DesignBranchHeadSHA, conflict.LastTakeInSHA == ""})
			}
		}
	}
	// An available operator retry is exempt (D-JL38); only an automatic candidate is proved.
	if rc := d.RetryCandidate; rc != nil && rc.Available && rc.Origin == "automatic" {
		donors = append(donors, carriedDonor{"automatic retry candidate", rc.BaseSHA, rc.HeadSHA, false})
	}
	if d.RunRequest != nil && !d.RunRequest.SessionTurn && d.Returned != nil && d.Returned.WorkerSession != nil {
		s := d.Returned.WorkerSession
		donors = append(donors, carriedDonor{"returned worker session", s.BaseSHA, s.HeadSHA, false})
	}
	if d.SplitDonor != nil && evaluatorNode(d) {
		donors = append(donors, carriedDonor{"split donor", d.SplitDonor.BaseSHA, d.SplitDonor.SHA, false})
	}
	err := l.readStore(ctx, func(r *store.Reader) error {
		for _, c := range donors {
			if c.head == "" {
				continue
			}
			var stale bool
			var e error
			if c.mergeBase {
				stale, e = l.staleAgainstTrunk(ctx, r, c.head, mainSHA, d.ItemID)
			} else {
				stale, e = lanepool.DonorPredatesTrunkUpdate(ctx, r, l.cfg.Root, c.base, c.head, mainSHA, d.ItemID)
			}
			if e != nil {
				return fmt.Errorf("prove %s %s of %s on trunk %s: %w", c.label, c.head, d.ItemID, mainSHA, e)
			}
			if stale {
				proof.stale[c.head] = true
			}
		}
		return l.proveItemPinAndLane(ctx, r, d, mainSHA, &proof)
	})
	if err != nil {
		return carriedProof{stale: map[string]bool{}}, err
	}
	return proof, nil
}

// proveItemPinAndLane is the lookup half of the item-pin and lane-worktree proofs. The pin is
// absent, dropped (its commit proved stale) or keep P; the lane is stale when its HEAD is a
// proved stale donor. Each commit is checked on its own against its merge-base with trunk.
func (l *Loop) proveItemPinAndLane(ctx context.Context, r *store.Reader, d Decision, mainSHA string, proof *carriedProof) error {
	exists, object, pinSHA, err := inspectItemPin(ctx, l.git, l.cfg.Root, d.ItemID)
	if err != nil {
		return fmt.Errorf("prove item pin of %s: %w", d.ItemID, err)
	}
	switch {
	case !exists:
		proof.pin = PinVerdict{Kind: PinVerdictAbsent}
	default:
		stale, e := proof.isStale(pinSHA), error(nil)
		if !stale {
			stale, e = l.staleAgainstTrunk(ctx, r, pinSHA, mainSHA, d.ItemID)
		}
		if e != nil {
			return fmt.Errorf("prove item pin %s of %s on trunk %s: %w", pinSHA, d.ItemID, mainSHA, e)
		}
		if stale {
			proof.pin = PinVerdict{Kind: PinVerdictDropped}
			proof.pinObject = object
		} else {
			proof.pin = PinVerdict{Kind: PinVerdictKeep, SHA: pinSHA}
		}
	}
	if d.LaneID == "" {
		return nil
	}
	lanePath := l.lanePath(d.LaneID)
	if _, statErr := os.Stat(lanePath); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("prove lane %s of %s: %w", d.LaneID, d.ItemID, statErr)
	}
	if _, statErr := os.Stat(filepath.Join(lanePath, ".git")); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("prove lane %s .git of %s: %w", d.LaneID, d.ItemID, statErr)
	}
	head, err := l.git(ctx, lanePath, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil {
		return fmt.Errorf("prove lane %s HEAD of %s: %w", d.LaneID, d.ItemID, err)
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return fmt.Errorf("prove lane %s HEAD of %s: resolves to no commit", d.LaneID, d.ItemID)
	}
	if proof.isStale(head) {
		proof.laneStale = true
		return nil
	}
	stale, err := l.staleAgainstTrunk(ctx, r, head, mainSHA, d.ItemID)
	if err != nil {
		return fmt.Errorf("prove lane %s HEAD %s of %s on trunk %s: %w", d.LaneID, head, d.ItemID, mainSHA, err)
	}
	proof.laneStale = stale
	return nil
}

// staleAgainstTrunk answers DonorPredatesTrunkUpdate for a commit whose base is its merge-base
// with trunk. A commit that is already on trunk, or descends from it, is never stale.
func (l *Loop) staleAgainstTrunk(ctx context.Context, r *store.Reader, head, mainSHA, itemID string) (bool, error) {
	base, err := l.git(ctx, l.cfg.Root, "merge-base", mainSHA, head)
	if err != nil {
		return false, err
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return false, fmt.Errorf("no merge-base of %s with trunk %s", head, mainSHA)
	}
	return lanepool.DonorPredatesTrunkUpdate(ctx, r, l.cfg.Root, base, head, mainSHA, itemID)
}

// applyItemPinAndLane is phase 2 of the pin and lane proofs. It runs only after phase 1
// returned no error: a pin proved stale is deleted with its old value as the guard, and a
// stale lane is reset to trunk. It returns the pin verdict the stager is handed.
func (l *Loop) applyItemPinAndLane(ctx context.Context, d Decision, proof carriedProof) (PinVerdict, error) {
	if !proof.inScope {
		return PinVerdict{Kind: PinVerdictExempt}, nil
	}
	if proof.pin.Kind == PinVerdictDropped {
		if _, err := l.git(ctx, l.cfg.Root, "update-ref", "-d", itemPinRef(d.ItemID), proof.pinObject); err != nil {
			// The guarded delete fails when the pin is already gone (removed after phase 1
			// read it): the drop has happened, so only a pin still present is an error.
			exists, _, _, inspectErr := inspectItemPin(ctx, l.git, l.cfg.Root, d.ItemID)
			if inspectErr != nil {
				return PinVerdict{}, fmt.Errorf("dropping stale item pin of %s: %w", d.ItemID, err)
			}
			if exists {
				return PinVerdict{}, fmt.Errorf("dropping stale item pin of %s: %w", d.ItemID, err)
			}
		}
	}
	if proof.laneStale {
		if err := l.resetLaneTo(ctx, d.LaneID, proof.mainSHA); err != nil {
			return PinVerdict{}, fmt.Errorf("resetting stale lane %s of %s: %w", d.LaneID, d.ItemID, err)
		}
	}
	return proof.pin, nil
}

// dropStaleCarriedHead is phase 2: it drops a carried head phase 1 proved stale, and only
// that head. The kept head, its item base, the continuation and the split donor go together;
// the objector session is not restored. Unrelated commits, sibling edits and D-JL38 operator
// retries are left as they are.
func dropStaleCarriedHead(spec *StageSpec, d *Decision, proof carriedProof) {
	if !proof.anyStale() {
		return
	}
	if proof.isStale(d.NodeBaseSHA) {
		d.NodeBaseSHA = ""
	}
	preserveCheckCandidate := isConflictAnswerNode(*d, "check") && d.RetryCandidate != nil && d.RetryCandidate.Available
	if proof.isStale(spec.KeptHeadSHA) && d.Reason != ReasonConflictAnswered && !preserveCheckCandidate {
		spec.KeptHeadSHA, spec.KeptItemBaseSHA, spec.Continue = "", "", false
	}
	if d.SplitDonor != nil && proof.isStale(d.SplitDonor.SHA) {
		d.SplitDonor = nil
	}
}

func (s *LaneStager) breakerTriageBrief(ctx context.Context, spec StageSpec, baseSHA string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "\n## Retry breaker diagnosis (read-only)\n\nTrigger: %s\n", quoteBriefLines(spec.BreakerTrigger))
	b.WriteString("Do not change the repository or store, run checks, or retry the work. Diagnose only from available evidence, even if access is limited. This ending replaces the generic RESULT/OBSTACLE instructions: do not use a footer or obstacle tool to report the diagnosis. Call finish_node with summary set to a string containing one JSON object, without Markdown fences. For example: `{\"verdict\":\"escalate_whale\",\"diagnosis\":\"The saved run has no verifier report; inspect the missing report before retrying.\"}`. Choose exactly one verdict: `close_obsolete` (include full `commit_sha` on trunk that makes the item obsolete), `retry_with_brief` (include a `findings` array with `problem`, repository-relative `paths`, and exactly one of `criterion` or `check` per finding; at least one name must match a refusal listed below), `amend_or_split`, `file_defect_and_wait` (include a reproducible `command` and an array of repository-relative `paths`), or `escalate_whale` (use this if the evidence is insufficient for any other verdict).\n")
	db, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return "", err
	}
	defer db.Close()
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		_, refusals, err := internalplanner.ReadBreakerBinding(r, spec.ItemID)
		if err != nil {
			return err
		}
		b.WriteString("\nFinding names in this breaker generation:\n")
		for _, refusal := range refusals {
			for _, name := range refusal.Criteria {
				fmt.Fprintf(&b, "- criterion: %s\n", quoteBriefLines(name))
			}
			for _, name := range refusal.Checks {
				fmt.Fprintf(&b, "- check: %s\n", quoteBriefLines(name))
			}
			if len(refusal.Criteria) == 0 && len(refusal.Checks) == 0 {
				fmt.Fprintf(&b, "- check: %s\n", quoteBriefLines(refusal.Step))
			}
		}
		b.WriteString("\nRecent runs and verifier/refusal findings:\n")
		rows, err := r.Query(`SELECT a.run_id, a.state, COALESCE(a.seat,''),
 COALESCE((SELECT substr(e.payload,1,1200) FROM events e WHERE e.object_id = a.run_id AND e.kind = ? ORDER BY e.seq DESC LIMIT 1),'')
 FROM runs a WHERE a.item_id = ? ORDER BY a.finished_at DESC LIMIT 8`, RefusalKind, spec.ItemID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id, state, seat, evidence string
			if err := rows.Scan(&id, &state, &seat, &evidence); err != nil {
				rows.Close()
				return err
			}
			fmt.Fprintf(&b, "- %s (%s, %s): %s\n", id, seat, state, quoteBriefLines(evidence))
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		b.WriteString("\nRecent split calls:\n")
		calls, err := item.ReadSplitCalls(r, spec.ItemID)
		if err != nil {
			return err
		}
		for i := len(calls) - 1; i >= 0 && i >= len(calls)-4; i-- {
			data, err := json.Marshal(calls[i])
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "- %s\n", quoteBriefLines(clip(string(data), 1200)))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	log, err := actionCommand(ctx, s.Root, "git", "log", "-12", "--format=%h %s", baseSHA, "--")
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "\nRecent trunk commits:\n\n%s\n", quoteBriefLines(clip(log, 2400)))
	return b.String(), nil
}

func (s *LaneStager) readEndingCriteria(ctx context.Context, itemID string, contract *run.EndingValidation) error {
	db, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.ReadTx(ctx, func(r *store.Reader) error {
		ids, err := item.LeftUndoneCriterionIDs(r, itemID)
		contract.LeftUndoneCriterionIDs = ids
		return err
	})
}
