// Reference: docs/reference/tillr-muse-backend.md
package drain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/depnotice"
	"github.com/mschulkind-oss/tillr-drain/internal/evidencebrief"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/liverun"
	"github.com/mschulkind-oss/tillr-drain/internal/openquestions"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/trunkgreen"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-drain/workflow"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// The lane directory's layout, as the brief template's own comment fixes it and the adapters
// read it. Staging is the one writer of these names: an adapter resolves them relative to
// the brief, and `run exec` makes them reachable by running the adapter with its working
// directory at the worktree inside the lane directory.
const (
	// WorktreeDir is the named target: a git worktree of the drained repository, and the
	// adapter's working directory. A run's change lands here and nowhere else. The name is
	// run's, because a request's working_dir defaults to it and run derives the request.
	WorktreeDir = run.WorktreeDir
	// BriefFile is the rendered brief.
	BriefFile = "brief.md"
	// FenceFile is the run's fence, one repo-relative prefix per line.
	FenceFile = "fence.txt"
	// AccessFile records whether the staged run has "read_only" or "write" worktree access.
	AccessFile = run.AccessFile
	// BaseSHAFile is the sha the run was staged from, pinned before launch.
	BaseSHAFile = "base_sha"
	// ItemBaseSHAFile and ItemFenceFile retain the whole-item boundary while
	// base_sha and fence.txt describe the currently staged node.
	ItemBaseSHAFile = "item_base_sha"
	ItemFenceFile   = "item_fence.txt"
	// TargetFile is the worktree the run's change lands in when it is not the lane
	// worktree: a fork-series item's checkout under `.forks/lanes/<lane>/<fork>`. The
	// lane worktree is still created and is still the boundary target, but the candidate
	// is the fork checkout's HEAD and the gate runs there.
	TargetFile = "target"
	// PatchRefFile is the branch a fork-series item's delivery moves, refs/heads/patch/<fork>.
	// It is absent on an item that names no fork checkout.
	PatchRefFile = "patch_ref"
)

// SessionIDFile (session.go) is the harness session this run is launched under. It is staged
// beside the brief because every adapter resolves its inputs relative to the brief, and
// `run-pi` reads exactly this name there.

// The repo-owned companions a change to a tillr module is obliged to touch. They are named
// once, here, because a fence that omits one refuses the work after it is done: each is a
// file the module's own contract runs through, so a lane that could not write it would have
// to land a change the gate's documentation suite then fails.
const (
	// tillrSkillPath is the `tillr-operating` skill: the loop's home, and the document that
	// says what each module owns and when a face refuses.
	tillrSkillPath = "yolo-packs/tillr/skills/tillr-operating/SKILL.md"
	// tillrDocsTest is the suite that holds every module README to the Known Gaps callout
	// and runs every face a document names against the binary.
	tillrDocsTest = "tools/tillr/tillrdocs/"
	// museBackendTest is the suite for the adapters under `tools/tillr-run/backends/`.
	museBackendTest = "tests/tillr-muse-backend.test.py"
)

// fencePaths answers the fence a run is held to: the item's own allowed_paths, plus the
// repo-owned companions a change to that path is obliged to touch.
//
// # The pack copy of a tillr module
//
// `tools/tillr*` is delivered twice — as the source tree, and as the pack's copy under
// `yolo-packs/tillr/files/local/share/tillr/<module>/`, which `just pack-sync` rewrites from
// the source and the gate's `pack-sync` check compares. A fence that names the source and not
// the copy makes every compliant change a `boundary-scope-escape` before the gate ever runs.
//
// Measured 2026-11-14, and it cost an item: a brief that told the lane to run `just pack-sync`
// produced a candidate that `fenceViolation` refused on
// `yolo-packs/tillr/files/local/share/tillr/tillr-view/web/README.md`, so `item-obs-archive`
// was failed on a fence the brief itself had made mandatory.
//
// # The gate companions
//
// The mirrors are not the only derived entry, and deriving only them reproduces the same
// defect one layer out: a change to a tillr module is obliged to touch that module's README
// (the documentation suite checks it), the operating skill and the documentation suite
// itself, and nothing in an item's `allowed_paths` names them. So the fence derives them from
// the module the item did name:
//
//   - `tools/<module>/README.md` when the fence names a sub-path *inside* the module. A fence
//     that names the module's own directory already covers the README.
//   - `tillrSkillPath` and `tillrDocsTest` for every tillr module: both are the contract the
//     module's documentation is read under, and both are repo-owned.
//   - `tools/tillr-loop/` as a whole whenever the fence reaches `tillr-loop`. That module is a
//     program and its README and `test.py` sit beside it, so a fence naming
//     `tools/tillr-loop/tillr-loop` barred a lane from the two files the change is judged by.
//     The drain's embedded copy and its pack mirror also travel with an adapter change.
//   - `museBackendTest` for `tools/tillr-run/backends/`: the suite for exactly the path it
//     is derived from.
//
// The fence is derived here rather than declared per item because forgetting it is silent,
// and this is the one place staging, the planner, the escape check and a resume all read.
// Every consumer goes through this function or `fenceText`; none of them repeats a rule.
func fencePaths(allowed []string) []string {
	return workflow.FencePaths(allowed)
}

// fenceText is the fence as staging writes it to the lane's FenceFile: the derived fence
// (fencePaths), one repo-relative path per line, newline-terminated. Staging writes this
// text and the planner parses the same text with fenceEntries, so a plan and the escape
// check that convicts a run cannot disagree about where a lane may write.
func fenceText(allowed []string) string {
	paths := fencePaths(allowed)
	if len(paths) == 0 {
		return ""
	}
	return strings.Join(paths, "\n") + "\n"
}

// tillrModule answers the module a fence path names when it names a tillr tool's source tree:
// `tools/tillr-view/` is `tillr-view`, and `tools/tillr-drain/drain/plan.go` is `tillr-drain`.
// A path outside `tools/` names no module, and neither does a tool whose name is not one.
func tillrModule(p string) (string, bool) {
	rest, ok := strings.CutPrefix(p, "tools/")
	if !ok {
		return "", false
	}
	module, _, _ := strings.Cut(rest, "/")
	if !strings.HasPrefix(module, "tillr") {
		return "", false
	}
	return module, true
}

// ForkTarget is a checkout selected by the recorded delivery decision and the
// patch ref the lander publishes.
type ForkTarget = remotesync.ForkTarget

// OutOfFence is the fixed half of the brief's fence section: the state outside the fence
// that is never a run's to touch, whatever command it chose. It is stated in paths because a
// fence is paths, and the same list holds for every item, so it is not a per-item value.
//
// The one path outside the fence that is a run's own is its scratch directory, and it is a
// bullet here because this is the only place a worker is told where scratch belongs: a
// scratch directory a worker cannot find is a scratch directory it puts in the repository,
// which is the fence violation the per-run durable directory exists to prevent. The path is
// the one `run exec` exports as YOLO_DURABLE_DIR, so it is a value and not a constant.
func OutOfFence(durableDir string) string {
	return "- the store, under the repository's .tillr directory;\n" +
		"- any other lane directory under the lane root;\n" +
		"- the main checkout, unless this brief names it as the target;\n" +
		"- git internals and refs other than the lane's own branch (including every patch/<fork> delivery branch);\n" +
		"- .forks/ outside the lane's own fork checkout;\n" +
		"- any edited or removed `tillr: item` directive comment. Only saved idea intake and document triage may add the declarations their task calls for;\n" +
		"- your scratch directory, " + durableDir + ": it is not part of the change, and it is the one path outside the target worktree that is yours to write."
}

// StageSpec is one dispatch as the stager reads it: the request's identity, the values the
// brief's header carries, and the commit the worktree is pinned to.
type StageSpec struct {
	Policy                 *Policy // policy in force at dispatch; seats are brief context, not adapter options
	Kind                   string
	IntakeSource           string
	Isolated               bool // parallel readers keep their own adapter metadata
	Continue               bool
	PreviousRunID          string
	Node                   *WorkflowStage
	InputPaths             map[string][]NodeInput
	PreviousReport         string
	PreviousReportText     string
	BlockConflict          *item.Conflict
	ObstacleAmendmentFacts string
	SplitCall              *item.SplitCall
	SplitCallWords         string
	SplitCallFindings      string
	SplitCallAmendments    []item.Amendment
	RewriteCall            *item.RewriteCall
	RewriteCallBrief       *amendmentBriefContext
	FilingRead             bool
	FilingReadCriteria     []amendmentCriterion
	FilingReadOutDir       string
	FilingReadAllowed      []string
	LeftUndone             []item.LeftUndoneEntry
	LeftUndoneBrief        *leftUndoneBriefContext
	LaneID                 string
	ItemID                 string
	RunID                  string
	Backend                string
	BaseSHA                string
	ItemBaseSHA            string
	WorkingDir             string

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
	WorktreePrepared  bool
	// checkInputs are the files the read-only check of a conflict answer is staged with,
	// as (name, body) pairs: the blocked item's statement and any prior contradictions.
	checkInputs [][2]string
	// RepeatedCall is the repeating-call ending this dispatch answers
	// (Decision.RepeatedCall). A non-nil value appends its note to the brief.
	RepeatedCall *RepeatedCall
	// UnreadFooter is the unread RESULT footer word that caused this step to restart.
	UnreadFooter string
	// TrunkRedNotice carries open trunk-fixer notices when staging a non-fixer run
	// while the trunk is red (OQ-GP7), so the worker does not spend its run on a failure
	// it did not cause.
	TrunkRedNotice  string
	BaseAdvanceNote string
	// AllowsNoChange is true on a single-worker@v1 work run or a planned-build@v1 plan run.
	AllowsNoChange bool
}

func allowsSingleWorkerNoChange(w *Workflow, stage *WorkflowStage, selected, itemID string, isFork bool, blockConflict *item.Conflict, conflict *ConflictBrief, deskDocument string) bool {
	if blockConflict != nil || conflict != nil || deskDocument != "" || item.IsCommentItem(itemID) || IsGeneratedRepair(itemID) || isForkRebaseItem(itemID) {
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

func allowsPlanNoChange(w *Workflow, stage *WorkflowStage, itemID string, isFork bool, blockConflict *item.Conflict, conflict *ConflictBrief, deskDocument string) bool {
	if blockConflict != nil || conflict != nil || deskDocument != "" || item.IsCommentItem(itemID) || IsGeneratedRepair(itemID) || isForkRebaseItem(itemID) {
		return false
	}
	if w == nil || w.Name != "planned-build" || w.Version != 1 || w.Revision != 0 || stage == nil {
		return false
	}
	return stage.ID == "plan" && (stage.Kind == "" || stage.Kind == "agent") && stage.Seat == "plan" && stage.Access == "read_only"
}

// ConflictBrief is the conflict a conflict-fix run is asked to resolve: the paths git
// reported, the CONFLICT lines that named them, the three-way markers the merge produced,
// and the two commits the merge was between. The brief carries all four because a model
// that has only the paths has to repeat the merge to see what conflicts, and a model that
// has only the markers cannot tell which side of the merge is the candidate.
type ConflictBrief struct {
	Paths         []string
	Reports       []string
	Markers       string
	CandidateDiff string
	HeadSHA       string
	TrunkSHA      string
	OriginalRunID string
	// ResetToTrunk is true when a continued session's worktree was reset cleanly onto
	// TrunkSHA rather than keeping the candidate branch (footer warm-session repair).
	ResetToTrunk bool
	// PreparedHead is the pinned head when the loop retired the candidate's item block on
	// top of HeadSHA. The brief tells the worker not to re-apply that loop-owned commit.
	PreparedHead string
	// MirrorOmitted is true when conflicting pack-mirror copies under
	// yolo-packs/tillr/files/local/share/tillr/ were omitted because pack-sync regenerates
	// them after the repair.
	MirrorOmitted bool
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
}

// openQuestionsSection is the worker brief's open-question guard (design
// docs/reference/tillr-per-step-question-holds.md Section 3.2). It is empty for a design plan run,
// a block-conflict or split-call run, a comment, an item with no design document, and a
// document with nothing open.
func (s *LaneStager) openQuestionsSection(ctx context.Context, recorded stagedItem, spec StageSpec) (string, error) {
	if s.Questions == nil || recorded.DesignDoc == "" || isDesignItemStaged(recorded) || spec.BlockConflict != nil || spec.SplitCall != nil || spec.RewriteCall != nil || spec.FilingRead || item.IsCommentItem(recorded.ItemID) {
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
func (s *LaneStager) Stage(ctx context.Context, spec StageSpec) error {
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
	if spec.BlockConflict != nil {
		recorded.AllowedPaths = blockConflictPaths(recorded, *spec.BlockConflict)
	}
	predictedAllowed := append([]string(nil), recorded.AllowedPaths...)
	delivery := recorded.Delivery
	if spec.BlockConflict != nil || spec.SplitCall != nil || spec.RewriteCall != nil || spec.FilingRead || len(spec.LeftUndone) > 0 || (spec.Node != nil && classificationNode(*spec.Node)) {
		delivery = deliveryDecision{}
	}
	fork := checkoutForDelivery(s.Root, spec.LaneID, delivery)
	if spec.BlockConflict == nil {
		recorded.AllowedPaths = nil
	}
	isFork := fork.Fork != ""
	if isFork {
		recorded.AllowedPaths = []string{fork.Path + "/"}
	}
	target, targetKind := primaryWorktree, "lane worktree"
	baseSHA := spec.BaseSHA
	if isFork {
		if err := s.ensureForkCheckout(ctx, spec, fork); err != nil {
			endRead()
			return err
		}
		if spec.KeptHeadSHA != "" {
			if err := s.restageForkAtKeptHead(ctx, spec, fork); err != nil {
				endRead()
				return err
			}
		} else if !spec.Continue {
			if err := s.refreshForkCheckout(ctx, fork); err != nil {
				endRead()
				return err
			}
		}
		// The candidate's base is the fork's own HEAD, not the trunk: the patch branch is
		// the delivery the item moves, and the lane worktree the boundary watches is still
		// cut from the trunk below.
		head, err := s.git(ctx, fork.Checkout, "rev-parse", "HEAD")
		if err != nil {
			endRead()
			return err
		}
		baseSHA = strings.TrimSpace(head)
		if spec.Continue {
			baseSHA = spec.BaseSHA
		}
		target, targetKind = fork.Checkout, "fork checkout"
	}
	itemBaseSHA := baseSHA
	worktreeSpec := spec
	restoredFromPin := ""
	if !isFork && !isPoolLaneName(spec.LaneID) {
		if _, statErr := os.Stat(primaryWorktree); os.IsNotExist(statErr) {
			if spec.Continue {
				if _, rErr := s.restoreCollectedWorktree(ctx, spec, laneDir, primaryWorktree); rErr != nil {
					endRead()
					return Externalf("restoring collected worktree for %s: %v", spec.ItemID, rErr)
				}
			} else if spec.KeptHeadSHA == "" && (spec.Returned != nil || spec.DesignContinuationHead != "") {
				// A retry candidate with no kept head is never restored from the item pin:
				// the run records the trunk tip as its base, and a lane at the pin does not
				// descend from it. The retry starts the workflow again on the trunk.
				if pinned, pErr := s.git(ctx, s.Root, "rev-parse", "--verify", itemPinRef(spec.ItemID)+"^{commit}"); pErr == nil {
					if sha := strings.TrimSpace(pinned); sha != "" {
						worktreeSpec.BaseSHA = sha
						restoredFromPin = sha
					}
				}
			}
		}
	}
	if spec.KeptHeadSHA != "" && !isFork {
		worktreeSpec.BaseSHA = spec.KeptHeadSHA
	}
	if spec.KeptItemBaseSHA != "" {
		// Where the checkout starts (or a prior node started) does not bound
		// the offer. Every kept candidate is offered against its recorded item base.
		baseSHA, itemBaseSHA = spec.KeptItemBaseSHA, spec.KeptItemBaseSHA
	}
	itemAllowed := append([]string(nil), recorded.AllowedPaths...)
	if spec.Node != nil {
		if spec.Continue && spec.KeptItemBaseSHA == "" {
			if spec.ItemBaseSHA != "" && !isFork {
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
		if isFork {
			node.WriteScope = WorkflowScope{Paths: forkFence(fork, node.WriteScope.Paths)}
		}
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
		if spec.KeptHeadSHA != "" && spec.KeptItemBaseSHA != "" && !isFork {
			if diff, derr := s.git(ctx, target, "diff", spec.KeptItemBaseSHA+".."+spec.KeptHeadSHA); derr == nil {
				lctx.CandidateDiff = diff
			}
		}
		spec.LeftUndoneBrief = &lctx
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
	values, err := briefValuesFor(recorded, spec, target, targetKind, baseSHA, durableDir, now().UTC())
	if err != nil {
		return err
	}
	for i := range values {
		if values[i].placeholder == "FACTS" {
			values[i].text = appendLaneEnvFacts(s.Root, durableDir, values[i].text)
		}
	}
	evidenceDigest := s.stageEvidence(ctx, spec, baseSHA, durableDir, values)
	ideaTask, ideaWords, err := s.ideaTask(ctx, spec.ItemID)
	if err != nil {
		return err
	}
	if ideaTask != "" {
		for i := range values {
			if values[i].placeholder == "TASK" {
				values[i].text = ideaTask
			}
			// The first saved line is the intake's display title, not template
			// syntax. Its unchanged text is in the suffix along with all words.
			if values[i].placeholder == "TITLE" {
				values[i].text = "Design the saved idea"
			}
		}
	}
	if requestWords != nil && spec.Conflict == nil && spec.BlockConflict == nil && spec.SplitCall == nil && spec.RewriteCall == nil && !spec.FilingRead {
		for i := range values {
			if values[i].placeholder == "TASK" {
				values[i].text = requestTask(recorded)
			}
		}
	}
	if item.ProseRewriteOriginal(spec.ItemID) != "" {
		task, err := s.proseRewriteTask(ctx, spec.ItemID)
		if err != nil {
			return err
		}
		for i := range values {
			if values[i].placeholder == "TASK" {
				values[i].text = task
			}
		}
	}
	if item.IsCommentItem(spec.ItemID) {
		task, err := s.commentTask(ctx, spec, durableDir)
		if err != nil {
			return err
		}
		for i := range values {
			if values[i].placeholder == "TASK" {
				values[i].text = task
			}
		}
	}
	earlier, err := preservedFacts(ctx, s.Store, spec)
	if err != nil {
		return err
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
				earlier = nhFacts + "\n\n" + strings.TrimSpace(earlier)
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
	if spec.preservedConflict != nil {
		earlier += spec.preservedConflict.Brief()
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
			earlier = fixerFacts + "\n\n" + strings.TrimSpace(earlier)
		} else {
			earlier = fixerFacts
		}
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
	if IsRemoteSyncItem(spec.ItemID) {
		trunkNotice = ""
	} else if trunkNotice == "" && !IsTrunkFixer(spec.ItemID) && s.Store != "" {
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
	if spec.SessionID != "" {
		previous, err := ReadSessionID(metadataDir)
		if err != nil {
			return err
		}
		if previous == spec.SessionID {
			capability, err = stagedEndingCapability(metadataDir)
			if err != nil {
				return err
			}
		}
	} else if spec.EndingCapability == run.EndingCallSuspends && !spec.Isolated && !isFork && spec.BlockConflict == nil && spec.SplitCall == nil && spec.RewriteCall == nil && !spec.FilingRead && !item.IsCommentItem(spec.ItemID) &&
		((spec.Node == nil && (recorded.Seat == "" || recorded.Seat == "build")) ||
			(spec.Node != nil && spec.Node.Kind == "agent" && spec.Node.Seat == "build" && spec.Node.Access == "write")) {
		capability = run.EndingCallSuspends
	}
	stagedUnprovedBase := trunkNotice != ""
	if !isFork && !IsTrunkFixer(spec.ItemID) && !IsRemoteSyncItem(spec.ItemID) && s.Root != "" && itemBaseSHA != "" {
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
	for i := range values {
		if values[i].placeholder == "FACTS" && earlier != "" {
			if strings.HasPrefix(values[i].text, "None carried:") {
				values[i].text = strings.TrimSpace(earlier)
			} else if strings.HasPrefix(earlier, "\n") {
				values[i].text += earlier
			} else {
				values[i].text = strings.TrimRight(values[i].text, "\n") + "\n\n" + strings.TrimSpace(earlier)
			}
		}
	}
	var brief, ending string
	classifyOnly := isClassifyNode(spec)
	if !classifyOnly {
		brief, err = renderBriefWithEnding(s.Template, recorded.ItemID, values, capability)
		if err != nil {
			return err
		}
		if capability == run.EndingCallSuspends {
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
		if isFork {
			method := "Commit the change in the named fork checkout, on its own branch."
			if isForkRebaseItem(spec.ItemID) {
				method = "This fork part is the exception to the brief's one-new-commit rule: rebase `main` in the named fork checkout and leave its exact, linear rebased head for the gate. Do not squash the patch commits into one or add a wrapper commit."
			}
			brief = strings.Replace(brief, "## Method\n", "## Method\n\n"+method+" Do not run `bin/pi-forks export`: the lander alone moves the patch branch after the candidate build gate passes and refreshes the shared cache. Do not edit the shared cache or another lane's checkout.\n", 1)
		}
		if item.IsCommentItem(spec.ItemID) {
			brief = strings.Replace(brief, "When the work is done, **commit it in the target worktree**", "For a reply-only answer, the task's no-commit exception overrides the ordinary commit requirement below.\n\nWhen the work is done, **commit it in the target worktree**", 1)
		}
		if c := spec.RetryCandidate; c != nil && c.Available && spec.preservedConflict != nil && !isFork {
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
			if capability == run.EndingCallSuspends {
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
		endWT := timeHandoffPhase(ctx, "ensure_worktree")
		err := s.ensureWorktree(ctx, worktreeSpec, laneDir, primaryWorktree)
		endWT()
		if err != nil {
			return err
		}
		if restoredFromPin != "" {
			s.replayPinOntoBase(ctx, primaryWorktree, restoredFromPin, spec.BaseSHA)
		}
	}
	if isNodeCheckout && spec.Node != nil {
		endWT := timeHandoffPhase(ctx, "ensure_node_worktree")
		err := s.ensureNodeWorktree(ctx, spec.ItemID, spec.Node.ID, worktree, baseSHA)
		endWT()
		if err != nil {
			return err
		}
	}
	endWrite := timeHandoffPhase(ctx, "stage_write")
	defer endWrite()
	if spec.DesignContinuationHead != "" {
		if _, err := s.git(ctx, worktree, "reset", "--hard", spec.DesignContinuationHead); err != nil {
			return err
		}
	}
	fence := fenceText(recorded.AllowedPaths)
	var depNoticeIDs []string
	if classifyOnly {
		brief, err = s.classifyBrief(spec, recorded, values, requestWords, ideaWords)
		if err != nil {
			return err
		}
	} else {
		guidance, err := itemGuidanceBrief(ctx, s.Store, spec.ItemID, worktree)
		if err != nil {
			return err
		}
		brief += guidance
		if isDesignItemStaged(recorded) && recorded.DesignDoc != "" && s.Store != "" {
			seat := stagedSeat(recorded, spec)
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
		}
		brief, err = s.workflowNodeBrief(spec, brief, true, fence)
		if err != nil {
			return err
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
		if ideaWords != nil {
			// Append only after all node instructions and brief rewrites. Preflight
			// excludes exactly these bytes through EOF from template checks, never
			// any of the nine required sections or the node's instructions.
			brief += fmt.Sprintf("\n## Saved idea words (verbatim; %d bytes)\n%s", len(ideaWords), ideaWords)
		}
		if requestWords != nil {
			var ams []item.Amendment
			var reps map[string][]item.CriterionReplacement
			var lu []item.LeftUndoneEntry
			if db, err := store.OpenRead(ctx, s.Store); err == nil {
				_ = db.ReadTx(ctx, func(r *store.Reader) error {
					ams, _ = item.Amendments(r, spec.ItemID)
					reps, _ = criterionReplacementsFor(r, spec.ItemID)
					if stagedSeat(recorded, spec) == "verify" {
						lu, _ = item.LeftUndoneEntries(r, spec.ItemID)
					}
					return nil
				})
				db.Close()
			}
			brief += formatWorkerAmendmentBrief(ams, reps)
			brief += formatVerifierLeftUndoneBody(lu)
			// The same byte-counted suffix as an idea's words, last, for the same reason.
			brief += requestWordsSuffix(requestWords)
		}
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
	if spec.FilingRead {
		stagedAccess = run.AccessReadOnly
	} else if spec.Node != nil && spec.Node.Access != "" {
		stagedAccess = spec.Node.Access
	} else if spec.SplitCall != nil || spec.RewriteCall != nil || spec.FilingRead || stagedSeat(recorded, spec) == "triage" {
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
	// A design run (and a read-only plan run) may spawn only read-only scouts, pinned
	// to the scout seat's route; the adapters read this file and enforce it at spawn.
	if sub, ok := policy.CompileSubagentPolicy(spec.Policy, stagedSeat(recorded, spec), stagedAccess); ok {
		files = append(files, stagedFile{policy.SubagentPolicyFile, string(policy.SubagentPolicyJSON(sub))})
	} else {
		// The lane is reused: an earlier design run's policy must not bind this run.
		path := filepath.Join(metadataDir, policy.SubagentPolicyFile)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return Externalf("clearing %s: %v", path, err)
		}
	}
	if spec.BlockConflict != nil {
		files = append(files, stagedFile{"conflict.json", mustJSON(spec.BlockConflict) + "\n"})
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
	if isFork {
		files = append(files,
			stagedFile{TargetFile, fork.Checkout + "\n"},
			stagedFile{PatchRefFile, fork.Ref + "\n"},
		)
	} else {
		// The lane is reused: an earlier fork-series item's target and patch ref would
		// otherwise send this ordinary item's checks into that fork checkout and its
		// landing onto that patch branch.
		for _, name := range []string{TargetFile, PatchRefFile} {
			path := filepath.Join(laneDir, name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return Externalf("clearing %s: %v", path, err)
			}
		}
	}
	if !spec.Continue && !isNodeCheckout && !spec.Isolated {
		if err := trunkgreen.Reset(laneDir); err != nil {
			return Externalf("resetting %s: %v", trunkgreen.FileName, err)
		}
		if stagedUnprovedBase && !isFork && !IsTrunkFixer(spec.ItemID) && !IsRemoteSyncItem(spec.ItemID) && itemBaseSHA != "" {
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
		if err := os.MkdirAll(filepath.Dir(copyFile.path), 0o755); err != nil {
			return Externalf("creating fixer log directory %s: %v", filepath.Dir(copyFile.path), err)
		}
		if err := os.WriteFile(copyFile.path, copyFile.body, 0o644); err != nil {
			return Externalf("writing fixer log %s: %v", copyFile.path, err)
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
	return nil
}

// checkRunID refuses a run id that cannot name a run's record directory, before anything is
// staged. The run id staging keys the per-run copy on is the id the store records for the run
// (`runs.run_id`, written by `run exec` from the same request), never a stamp taken here: a
// second clock in staging would file one run's brief under a name no run record carries. Since
// it is also a path component, an empty id or one that walks out of <root>/.tillr/loop is
// refused rather than written to.
func checkRunID(runID string) error {
	if runID == "" {
		return Usagef("staging needs a run id: it names the directory the run's brief, fence and base sha are kept in")
	}
	if runID == "." || runID == ".." || strings.ContainsAny(runID, `/\`) {
		return Usagef("the run id %q cannot name a directory: a run's records live at <root>/.tillr/loop/<run-id>", runID)
	}
	return nil
}

// isUnsafePathSegment reports whether id cannot safely name a single directory
// entry under a lane or item root.
func isUnsafePathSegment(id string) bool {
	if id == "" || id == "." || id == ".." || strings.HasPrefix(id, ".") {
		return true
	}
	if strings.ContainsAny(id, "/\\\x00") {
		return true
	}
	return filepath.Clean(id) != id || filepath.Base(id) != id
}

// checkItemID refuses an item id that is not safe as a single path segment or
// that has the shape of a pool or desk lane name, before staging builds any
// path from it.
func checkItemID(itemID string) error {
	if isUnsafePathSegment(itemID) {
		return Usagef("item id %q is not a safe single path segment: staging refuses to build a path from it", itemID)
	}
	if isPoolLaneName(itemID) {
		return Usagef("item id %q has the shape of a pool or desk lane name (lane-*, express-*, desk-*): staging refuses to build a path from it", itemID)
	}
	return nil
}

// checkLaneID refuses a lane id that is not safe as a single path segment before
// staging builds any path from it.
func checkLaneID(laneID string) error {
	if isUnsafePathSegment(laneID) {
		return Usagef("lane id %q is not a safe single path segment: staging refuses to build a path from it", laneID)
	}
	return nil
}

// stagedItem is what staging reads of an item: the fields the brief is rendered from. It is
// the item record's own JSON, read through the item package's show face so the columns and
// their meanings stay in one place.
type stagedItem struct {
	Delivery     deliveryDecision `json:"-"`
	ItemID       string           `json:"item_id"`
	Kind         string           `json:"kind"`
	IntakeSource string           `json:"intake_source"`
	Title        string           `json:"title"`
	BodyRef      string           `json:"body_ref"`
	Task         string           `json:"task"`
	DesignDoc    string           `json:"design_doc"`
	Seat         string           `json:"seat"`
	Workflow     string           `json:"workflow"`
	AllowedPaths []string         `json:"allowed_paths"`
	FiledRequest bool             `json:"-"`
	Criteria     []struct {
		CriterionID string `json:"criterion_id"`
		Text        string `json:"text"`
	} `json:"criteria"`
}

// docsDocumentPattern finds a design document path in a worker's report.
var docsDocumentPattern = regexp.MustCompile(`docs/[A-Za-z0-9._/-]+\.md`)

// blockConflictPaths is the fence of a design run answering a block conflict. A triage run
// writes its one document. A filed request has no item block, so its design run may update
// the design documents under docs/. Any other conflict allows the item's own document,
// plus the item's design document and, for a definition obstacle, a design document the
// worker's report names, because the obstacle may be a decision recorded there.
func blockConflictPaths(recorded stagedItem, c item.Conflict) []string {
	file, _, _ := strings.Cut(c.BodyRef, "#")
	if c.TriageVersion != "" {
		return []string{file}
	}
	if c.BodyRef == "" {
		return []string{"docs/"}
	}
	paths := []string{file}
	add := func(p string) {
		if p == "" {
			return
		}
		for _, have := range paths {
			if have == p {
				return
			}
		}
		paths = append(paths, p)
	}
	add(triageDocument(recorded.DesignDoc))
	if parseObstacle(c.Text).Kind == ObstacleDefinition {
		for _, match := range docsDocumentPattern.FindAllString(c.Text, -1) {
			add(triageDocument(match))
		}
	}
	return paths
}

// readItem answers one item's staged fields. The store is opened read-only: staging reads
// the board and writes only the lane directory, so it holds no write lock a run would wait
// on.
func (s *LaneStager) readItem(ctx context.Context, itemID string) (stagedItem, error) {
	return readStagedItem(ctx, s.Store, s.Root, itemID)
}

// readStagedItem answers one item's staged fields from one store. It is package-level because
// staging is not the only reader: a resume re-derives the item's fence before it continues a
// run, and the two readers must agree on what the item says.
func readStagedItem(ctx context.Context, storePath, root, itemID string) (stagedItem, error) {
	if itemID == "" {
		return stagedItem{}, Usagef("staging needs an item: a brief is about one item")
	}
	r, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return stagedItem{}, Incompatiblef("opening the store %s: %v", storePath, err)
	}
	defer r.Close()
	var env record.Envelope
	var delivery deliveryDecision
	if err := r.ReadTx(ctx, func(reader *store.Reader) error {
		found, err := item.ReadStored(reader, itemID, root)
		if err != nil {
			return err
		}
		env = found
		delivery, err = readDelivery(reader, itemID)
		return err
	}); err != nil {
		return stagedItem{}, Externalf("reading item %s: %v", itemID, err)
	}
	var recorded stagedItem
	if err := json.Unmarshal(env.Payload, &recorded); err != nil {
		return stagedItem{}, Internalf("reading item %s's payload: %v", itemID, err)
	}
	recorded.Delivery = delivery
	return recorded, nil
}

// ensureForkCheckout makes sure a fork-series item's checkout is there. A checkout the
// writer already materialized is left alone; one that is missing is materialized from the
// shared cache by the same driver a person uses, with PI_FORKS_ROOT naming this repository
// so a linked-worktree copy of the driver cannot put a second .forks inside the lane.
// Materializing is not the stage's design of the checkout: it is the driver's, and a
// refusal here names the command to run when the driver is not available.
func (s *LaneStager) ensureForkCheckout(ctx context.Context, spec StageSpec, fork ForkTarget) error {
	if info, err := os.Stat(fork.Checkout); err == nil && info.IsDir() {
		return nil
	}
	driver := filepath.Join(s.Root, "bin", "pi-forks")
	if info, err := os.Stat(driver); err != nil || info.IsDir() {
		return Externalf("the fork checkout %s is not there and %s is not a driver this repository has: run `bin/pi-forks setup --lane %s --fork %s` before staging this item",
			fork.Checkout, driver, spec.LaneID, fork.Fork)
	}
	materialize := func(args ...string) error {
		cmd := exec.CommandContext(ctx, driver, args...)
		cmd.Dir = s.Root
		cmd.Env = append(os.Environ(), "PI_FORKS_ROOT="+s.Root)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return Externalf("materializing the fork checkout %s: %v: %s %s",
				fork.Checkout, err, strings.TrimSpace(stderr.String()), strings.TrimSpace(string(out)))
		}
		return nil
	}
	if _, err := os.Stat(filepath.Join(s.Root, ".forks", fork.Fork)); os.IsNotExist(err) {
		if err := materialize("setup", "--fork", fork.Fork); err != nil {
			return err
		}
	}
	if err := materialize("setup", "--lane", spec.LaneID, "--fork", fork.Fork); err != nil {
		return err
	}
	if info, err := os.Stat(fork.Checkout); err != nil || !info.IsDir() {
		return Externalf("the fork driver answered success but %s is not a directory: a lane staged there cannot run", fork.Checkout)
	}
	return nil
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
func (s *LaneStager) restoreCollectedWorktree(ctx context.Context, spec StageSpec, laneDir, worktree string) (bool, error) {
	if isPoolLaneName(spec.LaneID) || spec.ItemID == "" {
		return false, nil
	}
	if _, err := os.Stat(worktree); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}
	pinned, err := s.git(ctx, s.Root, "rev-parse", "--verify", itemPinRef(spec.ItemID)+"^{commit}")
	if err != nil {
		return false, fmt.Errorf("missing item branch pin %s: %w", itemPinRef(spec.ItemID), err)
	}
	pinnedSHA := strings.TrimSpace(pinned)
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return false, err
	}
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		return false, err
	}
	branch := LaneBranch(s.LaneRoot, spec.LaneID)
	if err := withWorktreeRegistryLock(ctx, s.Root, func() error {
		if err := s.clearWorktree(ctx, worktree); err != nil {
			return err
		}
		_, err := s.git(ctx, s.Root, "worktree", "add", "--force", "-B", branch, worktree, pinnedSHA)
		if err := s.clearFailedAdd(ctx, worktree, err); err != nil {
			return err
		}
		s.replayPinOntoBase(ctx, worktree, pinnedSHA, spec.BaseSHA)
		return nil
	}); err != nil {
		return false, err
	}
	return true, nil
}

// replayPinOntoBase moves a worktree rebuilt from the item pin onto the attempt's recorded
// base when the pin does not descend from it. The pin is the last candidate the lane held,
// and a trunk commit can land between that candidate and the attempt that continues it
// (measured 2026-11-28: the pin sat on the trunk commit just before the recorded base, and the
// gate then refused the pair every pass). A replay that does not apply leaves the worktree on
// the pin; the gate guard (replayOffBaseCandidate) then routes or holds it by name.
func (s *LaneStager) replayPinOntoBase(ctx context.Context, worktree, pinned, base string) {
	if base == "" || base == pinned {
		return
	}
	if _, err := s.git(ctx, worktree, "merge-base", "--is-ancestor", base, pinned); err == nil {
		return
	}
	fork, err := s.git(ctx, worktree, "merge-base", base, pinned)
	fork = strings.TrimSpace(fork)
	if err != nil || fork == "" {
		return
	}
	if _, err := s.git(ctx, worktree, "rebase", "--onto", base, fork); err != nil {
		_, _ = s.git(ctx, worktree, "rebase", "--abort")
		_, _ = s.git(ctx, worktree, "reset", "-q", "--hard", pinned)
	}
}

func (s *LaneStager) ensureNodeWorktree(ctx context.Context, itemID, nodeID, worktree, baseSHA string) error {
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(worktree), 0o755); err != nil {
		return Externalf("creating node directory %s: %v", filepath.Dir(worktree), err)
	}
	branch := nodeLaneBranch(laneRootScope(s.LaneRoot), itemID, nodeID)
	if _, err := os.Stat(filepath.Join(worktree, ".git")); err == nil {
		if _, err := s.git(ctx, worktree, "checkout", "-f", "-B", branch, baseSHA); err == nil {
			if _, cleanErr := s.git(ctx, worktree, "clean", "-fdx"); cleanErr != nil {
				return cleanErr
			}
			return nil
		}
		if err := os.RemoveAll(worktree); err != nil {
			return Externalf("removing stale node worktree %s: %v", worktree, err)
		}
	}
	_, _ = s.git(ctx, s.Root, "worktree", "prune")
	if _, err := s.git(ctx, s.Root, "worktree", "add", "-f", "-B", branch, worktree, baseSHA); err != nil {
		return Externalf("staging node worktree %s at %s: %v", worktree, baseSHA, err)
	}
	return nil
}

func (s *LaneStager) ensureWorktree(ctx context.Context, spec StageSpec, laneDir, worktree string) error {
	if err := authorizeWorktreeRoot(s.Root); err != nil {
		return err
	}
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		return Externalf("creating the lane directory %s: %v", laneDir, err)
	}
	// Any existing worktree is checked, whatever its head: reuse and clearing both delete
	// untracked and modified files, so uncovered ones are refused before either runs.
	if _, err := os.Stat(filepath.Join(worktree, ".git")); err == nil {
		status, err := s.git(ctx, worktree, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return err
		}
		if strings.TrimSpace(status) != "" {
			covered, err := s.preservedLaneDirtyCovered(ctx, spec.LaneID, worktree)
			if err != nil {
				return err
			}
			if !covered {
				first := strings.TrimSpace(strings.Split(strings.TrimSpace(status), "\n")[0])
				return laneRefusalf(spec.LaneID, ReasonLaneUncommittedWork, "commit or remove the files, or reset the lane deliberately", "lane %s holds uncommitted work (%s)", spec.LaneID, first)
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
	// The branch is scoped by the lane root, so the holder of it is never a lane in another
	// root — but it can be this lane's own directory moved aside, and `worktree add -B`
	// answers that with a `fatal:` line that names no lane. The check runs before the
	// clearing so a refusal leaves the lane's previous worktree alone; one held at this
	// lane's own path is the registration we can reuse in place without touching the
	// worktree registry or taking land.lock.
	branch := LaneBranch(s.LaneRoot, spec.LaneID)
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
		reused := s.tryReuseWorktree(ctx, worktree, branch, spec.BaseSHA, *existing)
		endReuse()
		if reused {
			return nil
		}
	}
	return withWorktreeRegistryLock(ctx, s.Root, func() error {
		endClear := timeHandoffPhase(ctx, "clear_worktree")
		if err := s.clearWorktree(ctx, worktree); err != nil {
			endClear()
			return err
		}
		endClear()
		endAdd := timeHandoffPhase(ctx, "worktree_add")
		_, err := s.git(ctx, s.Root, "worktree", "add", "--force", "-B", branch, worktree, spec.BaseSHA)
		endAdd()
		return s.clearFailedAdd(ctx, worktree, err)
	})
}

// clearFailedAdd runs under the worktree registry lock after a `git worktree add` answered
// addErr. A killed or cancelled add leaves its registration locked "initializing", which
// git neither removes nor prunes, so the lane would sit with a lock no live process holds
// until some later staging happened to clear it. The lock is released and the half-made
// worktree removed now, on a context the failure did not cancel; a registration a live
// process holds, or one locked on purpose, is left alone. It answers addErr.
func (s *LaneStager) clearFailedAdd(ctx context.Context, worktree string, addErr error) error {
	if addErr == nil {
		return nil
	}
	cleanup := context.WithoutCancel(ctx)
	if err := releaseAbandonedRegistration(cleanup, s.Root, worktree); err != nil {
		return addErr
	}
	_, _ = s.git(cleanup, s.Root, "worktree", "remove", "--force", worktree)
	_ = os.RemoveAll(worktree)
	_, _ = s.git(cleanup, s.Root, "worktree", "prune")
	return addErr
}

func worktreeInProgress(gitDir string) bool {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "BISECT_LOG", "rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(gitDir, name)); err == nil {
			return true
		}
	}
	return false
}

// tryReuseWorktree resets an already-registered lane worktree in place without
// mutating .git/worktrees or acquiring land.lock. It returns false when the
// directory is missing, not a linked worktree, or cannot be reset cleanly, so
// the caller falls back to a full registry-locked recreate.
func (s *LaneStager) tryReuseWorktree(ctx context.Context, worktree, branch, baseSHA string, existing Worktree) bool {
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
	inProgress := worktreeInProgress(gitDir)
	if !inProgress && existing.Branch == "refs/heads/"+branch && existing.Head == baseSHA {
		status, err := s.git(ctx, worktree, "--no-optional-locks", "status", "--porcelain", "--untracked-files=all")
		if err == nil && strings.TrimSpace(status) == "" {
			return true
		}
	}
	if inProgress {
		for _, sub := range [][]string{{"merge", "--abort"}, {"rebase", "--abort"}, {"cherry-pick", "--abort"}, {"revert", "--abort"}} {
			_, _ = s.git(ctx, worktree, sub...)
		}
	}
	if _, err := s.git(ctx, worktree, "clean", "-fd"); err != nil {
		return false
	}
	if _, err := s.git(ctx, worktree, "checkout", "--force", "-B", branch, baseSHA); err != nil {
		return false
	}
	if _, err := s.git(ctx, worktree, "reset", "--hard", baseSHA); err != nil {
		return false
	}
	if _, err := s.git(ctx, worktree, "clean", "-fd"); err != nil {
		return false
	}
	return true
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
				covered, err = s.preservedLaneDirtyCovered(ctx, spec.LaneID, worktree)
				if err != nil {
					return err
				}
			}
			if strings.TrimSpace(status) != "" && !covered {
				first := strings.TrimSpace(strings.Split(strings.TrimSpace(status), "\n")[0])
				return laneRefusalf(spec.LaneID, ReasonLaneUncommittedWork,
					"commit or remove the files, or reset the lane deliberately",
					"lane %s holds uncommitted work (%s)", spec.LaneID, first)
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
	// A `git worktree add` killed mid-checkout leaves its registration locked
	// "initializing", which neither remove nor prune clears; with no live process holding
	// it, it is unlocked here. A registration a live process holds, or one locked on
	// purpose, is refused before anything is deleted.
	if err := releaseAbandonedRegistration(ctx, s.Root, worktree); err != nil {
		return err
	}
	// A worktree that is not registered answers "not a working tree" and is removed below; a
	// registered one that git refuses to remove has its directory removed here and its
	// registration pruned after.
	_, _ = s.git(ctx, s.Root, "worktree", "remove", "--force", worktree)
	if err := os.RemoveAll(worktree); err != nil {
		return Externalf("clearing the lane's worktree %s: %v", worktree, err)
	}
	if _, err := s.git(ctx, s.Root, "worktree", "prune"); err != nil {
		return err
	}
	return nil
}

// LaneBranch is the branch a lane's worktree commits onto, so a candidate is a named ref
// rather than an anonymous detached head. The loop's reset and the stager's worktree
// creation must name the same branch, so both use this.
//
// The branch is scoped by the lane root and not by the lane alone, because every lane root
// of a repository shares that repository's refs: `canary/lanes` and `.tillr/lanes` both
// staging `lane-1` are two lanes, and a branch named only for the lane makes the second one
// fail on `fatal: cannot force update the branch 'tillr/lane-1' used by worktree at ...`.
func LaneBranch(laneRoot, lane string) string {
	return "tillr/" + laneRootScope(laneRoot) + "/" + lane
}

// laneRootScope names one lane root in a ref: its last path component, made readable, and a
// short hash of the absolute path. The component is what an operator reads in
// `git log --all --graph`; the hash is what keeps two roots apart when their last components
// match, which is the normal case — a repository's own `.tillr/lanes` and the canary's
// `canary/lanes` are both `lanes`.
func laneRootScope(laneRoot string) string {
	abs, err := filepath.Abs(laneRoot)
	if err != nil {
		abs = filepath.Clean(laneRoot)
	}
	sum := sha256.Sum256([]byte(abs))
	return sanitizeRefComponent(filepath.Base(abs)) + "-" + hex.EncodeToString(sum[:4])
}

// sanitizeRefComponent keeps a path component typeable in a ref: git allows more than a
// shell prompt does, and a branch name an operator cannot paste back is a diagnostic of its
// own. Anything outside [a-z0-9_-] becomes a dash, and a component that sanitizes to nothing
// (the root directory) is `lane`.
func sanitizeRefComponent(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "lane"
	}
	return out
}

// branchHolder answers the worktree, other than target, that has branch checked out, or ""
// when no worktree claims it. `git worktree list` is the only source for that: a branch a
// live worktree has checked out cannot be updated with `-B`, whatever the caller believes
// about the registration.
func branchHolder(ctx context.Context, repo, branch, target string) (string, error) {
	worktrees, err := listWorktrees(ctx, repo)
	if err != nil {
		return "", err
	}
	for _, wt := range worktrees {
		if wt.Branch != "refs/heads/"+branch {
			continue
		}
		if samePath(wt.Path, target) {
			continue
		}
		return wt.Path, nil
	}
	return "", nil
}

// refuseBranchHeld refuses a lane whose branch a worktree at another path has checked out,
// naming that worktree and — when its path is the lane layout's — the lane root it belongs
// to. The holder is a lane directory moved aside rather than deleted, or a registration an
// earlier layout left behind; staging does not remove either, because a worktree it did not
// create may hold a candidate nobody has judged.
func refuseBranchHeld(lane, laneRoot, branch, holder string) error {
	owner := ""
	if filepath.Base(holder) == WorktreeDir {
		owner = fmt.Sprintf(" in the lane root %s", filepath.Dir(filepath.Dir(holder)))
	}
	return laneRefusalf(lane, ReasonLaneBranchHeld, fmt.Sprintf("remove the holding worktree (git worktree remove %s), or stage a different lane id", holder),
		"lane %s in %s cannot be staged: its branch %s is checked out by the worktree at %s%s, and a branch is checked out by one worktree at a time. A lane root scopes the branch, so this holder is a lane directory that was moved rather than deleted, or a registration an earlier layout left; staging does not delete a worktree it did not create. Remove it (git worktree remove %s) or stage a different lane id",
		lane, laneRoot, branch, holder, owner, holder)
}

// samePath answers whether two paths name the same directory, comparing absolute spellings
// and resolving symbolic links where both exist: `git worktree list` reports the canonical
// path, and a lane root reached through a symlink would otherwise never match the worktree
// it names.
func samePath(a, b string) bool {
	abs := func(p string) string {
		if resolved, err := filepath.Abs(p); err == nil {
			return resolved
		}
		return filepath.Clean(p)
	}
	if abs(a) == abs(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(abs(a))
	rb, errB := filepath.EvalSymlinks(abs(b))
	return errA == nil && errB == nil && ra == rb
}

// git runs one git command in a directory and answers its stdout. A failure is reported with
// git's own stderr, because "a git command failed" is not a diagnostic an operator can act
// on at 3am.
func (s *LaneStager) git(ctx context.Context, dir string, args ...string) (string, error) {
	if err := requireLaneWorktreeGit(dir, s.LaneRoot, args); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = withGitCeilingEnv(os.Environ(), s.LaneRoot)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", Externalf("git %s in %s: %v: %s", strings.Join(args, " "), dir, err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// placeholder is one `{{NAME}}` the template carries.
var placeholder = regexp.MustCompile(`\{\{([A-Z0-9_]+)\}\}`)

// briefValue is one template value and the item field it was rendered from. The field is the
// name the store's own record uses, so a refusal names the value an operator edits rather
// than the renderer's variable. It is empty for a fact about this run (the sha, the date,
// the lane's own paths), which no item field can be at fault for.
type briefValue struct {
	placeholder string
	text        string
	field       string
}

// briefValues is the template's values in the order a brace pair is attributed: the item's
// own fields first, in the order an operator reads them, then the run's facts. It is a slice
// rather than a map so two values carrying the same field (the title reaches both the
// header and the Task section) are reported as the field an operator would name, in a
// stable order, rather than as whichever placeholder a map happened to visit first.
type briefValues []briefValue

// itemFieldOrder is the order the item's fields are attributed in. The title is first of
// the non-id fields because it is the value an operator reads first, and because it also
// appears inside the Task section: a title carrying a brace pair must be reported as the
// title, not as the body reference it is next to.
var itemFieldOrder = []string{"item_id", "title", "body_ref", "criteria", "allowed_paths"}

// byName answers the values keyed by the placeholder the template spells.
func (v briefValues) byName() map[string]string {
	values := make(map[string]string, len(v))
	for _, value := range v {
		values[value.placeholder] = value.text
	}
	return values
}

// braceLiteralsFile is the lane file that tells an adapter's preflight how many `{{` pairs
// the staged brief carries on purpose, because they are the item's own text.
const braceLiteralsFile = "brace-literals"

var savedWordsHeading = regexp.MustCompile(`(?m)^## Saved (idea|request) words \(verbatim; [0-9]+ bytes\)$`)

// braceLiteralCount counts the `{{` pairs the adapter's preflight will see in a brief: those
// before the saved-words suffix, outside the quoted lines of the recorded sections. It is the
// same text preflight.sh checks, so what staging states is what the adapter counts.
func braceLiteralCount(brief string) int {
	if loc := savedWordsHeading.FindStringIndex(brief); loc != nil {
		brief = brief[:loc[0]]
	}
	count, recorded := 0, false
	for _, line := range strings.Split(brief, "\n") {
		switch {
		case line == "## Answered owner questions" || line == "## Design answers" || line == "## Retry reasons":
			recorded = true
		case strings.HasPrefix(line, "## "):
			recorded = false
		case recorded && strings.HasPrefix(line, ">"):
			continue
		}
		count += strings.Count(line, "{{")
	}
	return count
}

// renderBrief fills the template's placeholders and answers the brief.
//
// Two refusals make the result safe to launch. A placeholder the values do not carry is an
// unfilled template, refused by name. A brace pair the template itself carries outside its
// placeholders is the template's fault, and is refused naming the template. A brace pair in
// a value is the item's own text and is carried intact (see braceLiteralsFile).
//
// The template's specimens of a form this brief is not (its commented main-checkout header
// block, which carries placeholders of its own) are dropped before filling, because a
// commented placeholder would fail all of those checks.
func renderBrief(templatePath, itemID string, values briefValues) (string, error) {
	return renderBriefWithEnding(templatePath, itemID, values, run.EndingFooter)
}

func renderBriefWithEnding(templatePath, itemID string, values briefValues, capability string) (string, error) {
	if templatePath == "" {
		return "", Usagef("staging needs a brief template: pass --brief-template <path> naming tools/tillr-run/backends/brief-template.md")
	}
	raw, err := os.ReadFile(templatePath)
	if err != nil {
		return "", Externalf("reading the brief template %s: %v", templatePath, err)
	}
	provided := values.byName()
	body := dropTemplateComments(string(raw))
	if capability == run.EndingCallSuspends {
		body, err = callEndingBrief(body)
		if err != nil {
			return "", err
		}
	}
	missing := []string{}
	for _, found := range placeholder.FindAllStringSubmatch(body, -1) {
		if _, ok := provided[found[1]]; !ok {
			missing = append(missing, found[1])
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", Externalf("the brief template %s carries %s, which staging has no value for: a brief is refused rather than launched with an unfilled placeholder (the adapters refuse one too)",
			templatePath, strings.Join(dedupe(missing), ", "))
	}
	// The template's own residue: a brace pair that is not one of its placeholders, and so
	// cannot be filled from any value. That is the template's fault, and it would refuse
	// every item staged from it, so it is refused before any item is blamed for it.
	if strings.Contains(placeholder.ReplaceAllString(body, ""), "{{") {
		return "", Externalf("the brief template %s carries a '{{' that is not one of its placeholders: the template is the thing to fix, not the item, and a brief is refused rather than launched with an unfilled placeholder", templatePath)
	}
	// A brace pair in a value is carried intact: the substitution below is one pass, so text
	// that looks like a placeholder is never filled again. Staging records how many such pairs
	// the brief carries (braceLiteralsFile), which is how the adapter's preflight tells them
	// from an unfilled placeholder.
	rendered := placeholder.ReplaceAllStringFunc(body, func(found string) string {
		return provided[placeholder.FindStringSubmatch(found)[1]]
	})
	return rendered, nil
}

func scopedUnprovedBaseNotice(ctx context.Context, root, storePath, baseSHA, greenSHA, capability string, predicted []string) (string, bool) {
	dir, dirErr := heavy.Directory(ctx, root)
	if dirErr != nil {
		if greenSHA == "" || greenSHA != baseSHA {
			return unprovedBaseNotice(baseSHA, greenSHA, capability), true
		}
		return "", false
	}
	if _, statErr := os.Stat(filepath.Join(dir, heavy.CheckWatermarksFile)); os.IsNotExist(statErr) {
		if greenSHA == "" || greenSHA != baseSHA {
			return unprovedBaseNotice(baseSHA, greenSHA, capability), true
		}
		return "", false
	}
	activeChecks, _ := heavy.ReadActiveHeavyDeclarations(root)
	wm, wmErr := heavy.ReadCheckWatermarks(ctx, root, dir, storePath, activeChecks)
	if wmErr != nil && len(wm.Checks) == 0 {
		return unprovedBaseNotice(baseSHA, greenSHA, capability), true
	}
	ids := make([]string, 0, len(wm.Checks))
	for id := range wm.Checks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var overlapping []heavy.CheckWatermark
	for _, id := range ids {
		c := wm.Checks[id]
		if len(predicted) > 0 {
			overlap, _ := heavy.WatermarkScopesOverlap(predicted, c)
			if !overlap {
				continue
			}
		}
		if c.Status == "green" && c.GreenCommit != "" {
			if c.GreenCommit == baseSHA {
				continue
			}
			if anc, err := fixer.TrunkAncestor(ctx, root, baseSHA, c.GreenCommit); err == nil && anc {
				continue
			}
		}
		overlapping = append(overlapping, c)
	}
	if len(overlapping) == 0 {
		return "", false
	}
	return unprovedBaseNotice(baseSHA, greenSHA, capability, overlapping...), true
}

// unprovedBaseNotice warns a worker when its lane starts from a commit other than
// refs/tillr/green so unrelated trunk failures are reported as a trunk obstacle rather
// than fixed inside the item.
func unprovedBaseNotice(baseSHA, greenSHA, capability string, overlapping ...heavy.CheckWatermark) string {
	where := "no proved green commit is recorded yet"
	if greenSHA != "" {
		where = "the proved green commit is " + shortSHA(greenSHA)
	}
	report := "naming the failing checks in `CHECKS:` and this base in `BASE:`, as described under Report shape"
	if capability == run.EndingCallSuspends {
		report = "calling `obstacle` with `kind: \"trunk\"`, the failing checks in `checks`, and this base in `base`"
	}
	detail := ""
	if len(overlapping) > 0 {
		parts := make([]string, 0, len(overlapping))
		for _, c := range overlapping {
			status := c.Status
			if status == "" {
				status = "unknown"
			}
			if status == "green" && c.GreenCommit != "" {
				status = "green at " + shortSHA(c.GreenCommit)
			}
			if c.FixerItem != "" {
				parts = append(parts, fmt.Sprintf("%s (%s, fixer: %s)", c.CheckID, status, c.FixerItem))
			} else {
				parts = append(parts, fmt.Sprintf("%s (%s)", c.CheckID, status))
			}
		}
		detail = " Overlapping checks not green at this base: " + strings.Join(parts, ", ") + "."
	}
	return fmt.Sprintf(
		"Unproved base warning: this lane's base (%s) is unproved (%s).%s "+
			"A failing test that your change did not touch may already be red on the trunk. "+
			"Do not fix unrelated trunk failures inside this item; report them as a `trunk` obstacle (%s).",
		shortSHA(baseSHA), where, detail, report,
	)
}

// dropTemplateComments removes every HTML comment in the template. A comment is the
// template's note to its maintainers — a specimen of a form this brief is not, or how the
// template is filled — and a brief is read by a worker nobody answers, for whom such a note
// reads as part of the task. Measured on 2026-11-18: at one Sol 6.2 stop point, 0 of 8
// replays continued with the leading note in the brief and 8 of 8 without it. Values are
// substituted after this, so a comment inside an item's own text is never touched.
func dropTemplateComments(body string) string {
	var out strings.Builder
	rest := body
	for {
		start := strings.Index(rest, "<!--")
		if start < 0 {
			out.WriteString(rest)
			return out.String()
		}
		end := strings.Index(rest[start:], "-->")
		if end < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:start])
		rest = strings.TrimPrefix(rest[start+end+len("-->"):], "\n")
	}
}

// dedupe answers the names once each, in order, so a template that names a missing
// placeholder twice is reported once.
func dedupe(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// DesignDocumentRule instructs build-type seats not to edit design documents, and instead
// to end with an obstacle naming the document and needed edit so the design seat makes it.
const DesignDocumentRule = "Only an item's designer changes a design document: when the change needs a design document edited, do not make the edit; end with an obstacle that names the document and the edit needed, so the design seat makes it."

// FiledRequestFlawRule instructs worker seats on filed requests to finish buildable work
// and submit a left-undone list rather than stopping unless nothing can be built (P7).
const FiledRequestFlawRule = "On a filed request, when you meet a flaw or a sentence or criterion you cannot carry out (`other-seat`, `tree-does-not-establish`, `tree-contradicts`, or `ruling-forbids`) that leaves other work buildable, finish the rest, commit, and submit a `left_undone` list (via `land` or a `LEFT-UNDONE:` JSON block before `RESULT: done`); end with `OBSTACLE: definition` only when nothing can be built (P7)."

// DesignProvenanceRule instructs the design seat to record designer and operator decisions
// as theirs, and never to present an unquoted decision as an owner ruling (design D-JL19).
const DesignProvenanceRule = "A decision the designer or operator made (including a filed request and any mechanism, format, field names, or rejected alternatives the design seat writes) is recorded as theirs — never presented as the owner's ruling, and marked in prose and Decision Ledger rows as the designer's (or from an operator request) that the owner may overturn — and only a quoted owner statement is recorded as an owner ruling (quoting the owner's dated words verbatim)."

// DesignOpenQuestionRule enforces docs/reference/operating-rulings.md §2.2a (open-question
// gate for design documents) in design-seat briefs.
const DesignOpenQuestionRule = "Open-question gate (§2.2a): zero open questions is a valid and preferred outcome when standing rulings and standard engineering practice already decide the design. Apply standing rulings (Principle Zero / `R-OD1`, generic language-agnostic core, convention over configuration, no silent fallbacks) as hard constraints that prune options before writing any OQ. Open an OQ only for (a) a genuine unresolved product/policy call, or (b) a real contradiction between two standing rulings (naming the exact contradiction) — never to re-confirm an uncontested ruling or rubber-stamp standard engineering (such as exponential backoff)."

// DesignCompanionPlanRule enforces docs/reference/operating-rulings.md §2.4 (companion
// plans are general advice, updated in place without blob-SHA restamping) in design-seat briefs.
const DesignCompanionPlanRule = "Companion plans (`<topic>-plan.md`) are general advice (§2.4): whenever you edit a design document and a companion `<topic>-plan.md` exists, update the companion plan in the same commit when requirements, decisions, or task scope changed (no `**Design stamped at:**` blob stamp is required; leave the `plan` seat as the last defense on plan quality)."

// DesignDecisionRule instructs the build seat, on its first turn, to check the governing
// design decisions and to hand a design change it needs to the design seat (D-PSS2).
const DesignDecisionRule = "On turn 1, before editing code, check the governing docs/design/ decisions for this task. When fulfilling the task alters or requires a design decision those documents do not settle, stop immediately without editing and end with `OBSTACLE: definition` (with `CRITERIA:`, `EVIDENCE:`, and `DECISIONS:` where applicable) so the design seat updates docs/design/ first."

// carriesDesignDecisionRule answers whether a seat's brief carries DesignDecisionRule.
func carriesDesignDecisionRule(seat string) bool {
	return seat == "build"
}

// stagedSeat answers the seat that a staged run acts on.
func stagedSeat(recorded stagedItem, spec StageSpec) string {
	if spec.FilingRead {
		return item.SeatScout
	}
	if spec.BlockConflict != nil || spec.SplitCall != nil || spec.RewriteCall != nil || len(spec.LeftUndone) > 0 {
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

// carriesDesignDocumentRule answers whether a seat's brief carries DesignDocumentRule.
func carriesDesignDocumentRule(seat string) bool {
	switch seat {
	case "build", "edit", "docs", "test-write", "tricky":
		return true
	default:
		return false
	}
}

// carriesDesignProvenanceRule answers whether a seat's brief carries DesignProvenanceRule.
func carriesDesignProvenanceRule(seat string) bool {
	return seat == "design"
}

// carriesDesignOpenQuestionRule answers whether a seat's brief carries DesignOpenQuestionRule.
func carriesDesignOpenQuestionRule(seat string) bool {
	return seat == "design"
}

// carriesDesignCompanionPlanRule answers whether a seat's brief carries DesignCompanionPlanRule.
func carriesDesignCompanionPlanRule(seat string) bool {
	return seat == "design"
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
	// first criterion's text followed by the rest already numbered: an item with four
	// criteria renders four numbered lines and one with one renders one.
	criteria := "None stored: the request needs criteria before it can be built."
	if len(recorded.Criteria) > 0 {
		criteria = recorded.Criteria[0].Text
		for i, c := range recorded.Criteria[1:] {
			criteria += fmt.Sprintf("\n%d. %s", i+2, c.Text)
		}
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
		settled = "This is a trunk fixer the loop filed for a red check: its criterion is the whole brief. A `trunk` obstacle is not open to it, since repairing the trunk is its work. " + GeneratedRepairRule
	}
	if isForkRebaseItem(recorded.ItemID) && spec.Conflict == nil {
		task = "Carry out the current fork rebase request's criterion. The lane's delivery target says which piece to perform; this request has no document block."
		settled = "The gate observed upstream drift. Keep the two delivery pieces separate when a fork piece is required. An unresolved conflict that needs a product decision is an `owner` obstacle."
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
		task = fmt.Sprintf("Answer conflict %s raised by run %s against %s. Your brief is the complete conflict record at %s. Read it before editing. Amend only that item's block; do not implement the original work.", c.ConflictID, c.RunID, c.BodyRef, filepath.Join(filepath.Dir(target), "conflict.json"))
		criteria = "The document's item block is amended to answer the recorded conflict. Leave its directive and item identity intact."
		settled = "This run acts on the design seat. A commit that passes the gate and lands is your answer, whatever it changes, and returns the original work to its own seat; a commit the gate refuses comes back to the design seat to fix. To object without a commit, end your report with a line `" + DesignNextActorField + ": build` when the block stands as written and the worker should build it, or `" + DesignNextActorField + ": owner` when only the owner can rule; a report that commits nothing and names no next actor, even one of blocked, comes back to the design seat to state it."
		if c.TriageVersion != "" {
			task = triageTask(recorded)
			criteria = requestCriteria
			settled = "Document-fed workflow prerequisite: an item needs a document block before it is built. This is its one triage run for this request version."
		}
		if c.TriageVersion == "" && c.BodyRef == "" {
			// A filed request has no item block, and the design seat must never add one.
			task = obstacleBriefTask(*c, filepath.Join(filepath.Dir(target), "conflict.json"), durableDir)
			criteria = "The recorded conflict is answered with amendment-statement.json, split-statement.json, NO-AMENDMENT: <reason>, or OBSTACLE: owner (editing docs/ only when a design decision is missing or changes). No item block is added, edited or removed."
			settled = strings.Replace(settled, "when the block stands as written", "when the request stands as written", 1) + "\n\n" + obstacleBriefSettled(durableDir)
			if spec.ObstacleAmendmentFacts != "" {
				if facts != "" {
					facts += "\n\n"
				}
				facts += spec.ObstacleAmendmentFacts
			}
		} else if c.TriageVersion == "" && len(recorded.AllowedPaths) > 1 {
			task = fmt.Sprintf("Answer conflict %s raised by run %s against %s. Your brief is the complete conflict record at %s. Read it before editing. Amend the item's block, or the design document under docs/ that the conflict names, so it answers the conflict; do not implement the original work.", c.ConflictID, c.RunID, c.BodyRef, filepath.Join(filepath.Dir(target), "conflict.json"))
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
	if seat == "design" && spec.BlockConflict != nil && spec.BlockConflict.TriageVersion == "" {
		settled += "\n\n" + policy.ConflictDesignTriage + "\n\n" + policy.ConflictDesignEarlyLanding
	}
	// The order matters: it is the order a brace pair is attributed in, and the item's own
	// fields come first so the record — not the run — is what a refusal names. TASK carries
	// the body reference, and the title it repeats is attributed through TITLE above it.
	return briefValues{
		{placeholder: "ITEM_ID", text: recorded.ItemID, field: "item_id"},
		{placeholder: "TITLE", text: recorded.Title, field: "title"},
		{placeholder: "TASK", text: task, field: taskField(recorded)},
		{placeholder: "CRITERION_1", text: criteria, field: "criteria"},
		{placeholder: "RUN_ID", text: spec.RunID},
		{placeholder: "BACKEND", text: spec.Backend},
		{placeholder: "SEAT_LINES", text: seatLines(spec.Policy)},
		{placeholder: "BASE_SHA", text: baseSHA},
		{placeholder: "TARGET", text: target},
		{placeholder: "TARGET_KIND", text: targetKind},
		{placeholder: "DATE", text: at.Format("2006-01-02")},
		// The unit travels with the number, because the brief says "none" for a run with no
		// wall: "Timeout: 0 seconds" would read as a wall that fires immediately, and
		// appending the unit in the template would print "none seconds" (design D-RW1).
		{placeholder: "TIMEOUT_SECONDS", text: wallWords(spec.TimeoutMS)},
		{placeholder: "OUT_OF_FENCE_PATHS", text: OutOfFence(durableDir)},
		{placeholder: "SETTLED", text: settled},
		{placeholder: "FACTS", text: facts},
		{placeholder: "METHOD", text: "The item states no method. Change what the work needs, and nothing else; write the failing reproduction first where this repository's rules require one."},
		{placeholder: "VERIFICATION", text: "None recorded: this item carries no verification command of its own. Run targeted checks for the change."},
	}, nil
}

// seatLines describes every mapped seat in stable order, without choosing a backend.
func seatLines(policy *Policy) string {
	if policy == nil {
		return "No seats are mapped by the policy in force."
	}
	names := policy.SeatNames()
	if len(names) == 0 {
		return "No seats are mapped by the policy in force."
	}
	readOnly := make(map[string]bool, len(policy.ReadOnlySeats))
	for _, name := range policy.ReadOnlySeats {
		readOnly[name] = true
	}
	lines := make([]string, 0, len(names))
	for _, name := range names {
		line := "- `" + name + "`"
		if readOnly[name] {
			line += " (read-only)"
		}
		if purpose := policy.SeatPurposes[name]; purpose != "" {
			line += " — " + strings.Join(strings.Fields(purpose), " ")
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// wallWords is the brief's Timeout line: the wall in seconds with its unit, or "none" for
// a run that carries no wall at all.
func wallWords(timeoutMS int) string {
	if timeoutMS <= 0 {
		return "none"
	}
	return fmt.Sprintf("%d seconds", timeoutMS/1000)
}

func taskField(recorded stagedItem) string {
	if strings.Contains(recorded.Task, "{{") || strings.Contains(recorded.Task, "}}") {
		return "task"
	}
	return "body_ref"
}

// taskSection is the brief's statement of the work: the item's title as the outcome, and
// where the item's own words are. Staging carries the body reference rather than a copy of
// the document, because the document is the only copy and a copy would be a second place for
// it to rot.
func taskSection(recorded stagedItem) string {
	if strings.TrimSpace(recorded.Task) != "" {
		text := recorded.Title + "\n\n" + recorded.Task
		if recorded.BodyRef != "" {
			text += fmt.Sprintf("\n\nThe item's body is %s. Staging carries that reference, not a copy: read it there.", recorded.BodyRef)
		}
		return text
	}
	if recorded.BodyRef == "" {
		return recorded.Title + "\n\nThe item carries no body reference: its criteria below are the whole of what it states."
	}
	return fmt.Sprintf("%s\n\nThe item's body is %s. Staging carries that reference, not a copy: read it there.", recorded.Title, recorded.BodyRef)
}

// conflictTask is the brief's statement of a conflict-fix run: the outcome is the item's
// own, and the fact the run must act on is that the candidate's change no longer squashes
// onto the trunk it has to land on.
func conflictTask(recorded stagedItem, conflict ConflictBrief, continued bool) string {
	if continued && !conflict.ResetToTrunk {
		task := fmt.Sprintf("%s\n\nThe candidate's change (head %s) does not squash onto the moved trunk (%s). This retained checkout holds your change: reconcile it with the trunk, resolve the conflicts below, and commit the resolution. The earlier run was %s, and its head is pinned at refs/tillr/runs/%s.",
			recorded.Title, conflict.HeadSHA, conflict.TrunkSHA, conflict.OriginalRunID, conflict.OriginalRunID)
		if conflict.PreparedHead != "" && conflict.PreparedHead != conflict.HeadSHA {
			task += fmt.Sprintf(" The pinned ref is %s: your change plus the loop's own commit retiring this item's block. The retained checkout holds your head %s without that retirement; the loop retires the block again after your fix.", conflict.PreparedHead, conflict.HeadSHA)
		}
		return task
	}
	intro := "This is the item's one conflict-fix run."
	if continued {
		intro = "Continuing your warm session on the moved trunk."
	}
	task := fmt.Sprintf("%s\n\n%s The candidate's change (head %s) does not squash onto the moved trunk (%s): re-apply it, resolve the conflicts below, and commit the resolution. Its first run was %s, and its head is pinned at refs/tillr/runs/%s so nothing is lost when this lane was reset.",
		recorded.Title, intro, conflict.HeadSHA, conflict.TrunkSHA, conflict.OriginalRunID, conflict.OriginalRunID)
	if conflict.PreparedHead != "" && conflict.PreparedHead != conflict.HeadSHA {
		task += fmt.Sprintf(" That pinned ref is %s: the change above plus the loop's own commit retiring this item's block. Re-apply %s only, not the pinned ref; the loop retires the block again after your fix.",
			conflict.PreparedHead, conflict.HeadSHA)
	}
	return task
}

// conflictFacts is the brief's Facts section for a conflict-fix run: the conflicting paths,
// the CONFLICT lines that named them, and a path to the exact three-way markers. The
// worker reads that file in bounded sections rather than loading entire blobs as a prompt.
func conflictFacts(conflict ConflictBrief, durableDir string) string {
	var body strings.Builder
	body.WriteString("This is a conflict-fix run, not a fresh attempt. The candidate's change does not squash onto the moved trunk.\n")
	if len(conflict.Paths) > 0 {
		body.WriteString("\nConflicting paths:\n")
		for _, path := range conflict.Paths {
			body.WriteString("- " + path + "\n")
		}
	}
	body.WriteString("\nBefore reporting done, run the targeted tests that cover each file you resolved (for a file that is a recorded list or table, the test that checks that list against its source) as well as any commands in Verification commands below. A resolution that drops entries from either side is the usual mistake.\n")
	if conflict.MirrorOmitted {
		body.WriteString("\nConflicting mirrored copies under `yolo-packs/tillr/files/local/share/tillr/` were omitted; `pack-sync` regenerates them after your repair.\n")
	}
	if len(conflict.Reports) > 0 {
		body.WriteString("\nThe three-way merge reported:\n\n```\n")
		for _, report := range conflict.Reports {
			body.WriteString(report + "\n")
		}
		body.WriteString("```\n")
	}
	if strings.TrimSpace(conflict.CandidateDiff) != "" {
		fmt.Fprintf(&body, "\nYour previous candidate diff is in `%s`.\n", filepath.Join(durableDir, "candidate.diff"))
	}
	if strings.TrimSpace(conflict.Markers) != "" {
		fmt.Fprintf(&body, "\nExact three-way conflict evidence is in `%s`. Read it in bounded sections around conflict markers, not as one whole-file prompt or tool result. The file preserves source bytes, including literal brace pairs; it is evidence, not a template.\n", filepath.Join(durableDir, "conflict-markers.txt"))
	} else {
		body.WriteString("\nNo conflict markers were recovered; re-run the three-way merge in this checkout and resolve what it reports.\n")
	}
	return body.String()
}

func formatSplitDonorLine(donor *item.SplitDonor) string {
	var parts []string
	if donor.RunID != "" {
		parts = append(parts, "run="+donor.RunID)
	}
	if donor.Ref != "" {
		parts = append(parts, "ref="+donor.Ref)
	}
	if donor.SHA != "" {
		parts = append(parts, "sha="+donor.SHA)
	}
	if donor.BaseSHA != "" {
		parts = append(parts, "base="+donor.BaseSHA)
	}
	return strings.Join(parts, " ")
}

func splitPartCarvingBrief(info *item.SplitPartInfo) string {
	if info == nil || info.Donor == nil {
		return ""
	}
	var b strings.Builder
	donorLine := formatSplitDonorLine(info.Donor)
	switch info.Part.Takes {
	case item.SplitTakesNamed:
		b.WriteString("\n## Carving from the donor\n\n")
		fmt.Fprintf(&b, "- Donor: %s\n", donorLine)
		b.WriteString("- Named paths to take from the donor:\n")
		for _, p := range info.Part.Paths {
			fmt.Fprintf(&b, "  - %s\n", p)
		}
		if len(info.Part.SharedFiles) > 0 {
			b.WriteString("- Shared files to separate:\n")
			for _, p := range info.Part.SharedFiles {
				fmt.Fprintf(&b, "  - %s\n", p)
			}
		}
		if len(info.Part.InheritedFindings) > 0 {
			b.WriteString("- Inherited findings from the refused candidate (word for word):\n")
			for _, f := range info.Part.InheritedFindings {
				fmt.Fprintf(&b, "  - %s\n", f)
			}
		}
		b.WriteString(`
Carving rules:
- Take the named work from the donor starting from the current trunk rather than rebuilding it.
- Change beyond the taken work only where needed for the share to stand alone or resolve conflicts.
- The named paths are instructions, not a write fence; your verifier judges whether you changed only what this share needs.
- Regenerate derived files (for example, the pack copy via ` + "`just pack-sync`" + `); never carve them from the donor.
`)
	case item.SplitTakesWhole:
		b.WriteString("\n## Donor candidate taken whole\n\n")
		fmt.Fprintf(&b, "- Donor taken whole: %s\n", donorLine)
		if len(info.Part.InheritedFindings) > 0 {
			b.WriteString("- Inherited findings from the refused candidate (word for word):\n")
			for _, f := range info.Part.InheritedFindings {
				fmt.Fprintf(&b, "  - %s\n", f)
			}
		}
	default:
		if len(info.Part.InheritedFindings) == 0 {
			return ""
		}
		b.WriteString("\n## Inherited findings from the refused candidate\n\n")
		fmt.Fprintf(&b, "- Donor: %s\n", donorLine)
		for _, f := range info.Part.InheritedFindings {
			fmt.Fprintf(&b, "- %s\n", f)
		}
	}
	return b.String()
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
		if values[i].placeholder == "VERIFICATION" {
			values[i].text = evidencebrief.RewriteVerification(values[i].text, granted)
		}
	}
	if spec.SplitCall != nil || spec.BlockConflict != nil || spec.RewriteCall != nil || spec.FilingRead || s.Root == "" {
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
		if values[i].placeholder == "FACTS" {
			if strings.HasPrefix(values[i].text, "None carried:") {
				values[i].text = digest
			} else {
				values[i].text = strings.TrimRight(values[i].text, "\n") + "\n\n" + digest
			}
		}
	}
	return ""
}

func appendLaneEnvFacts(root, durableDir, facts string) string {
	if root == "" {
		return facts
	}
	decls, err := settings.ReadLaneEnv(root)
	if err != nil || len(decls) == 0 {
		return facts
	}
	resolved := settings.ResolveLaneEnv(decls, os.LookupEnv)
	section := settings.FormatLaneEnvBriefSection(resolved, durableDir)
	if section == "" {
		return facts
	}
	trimmed := strings.TrimSpace(facts)
	if trimmed == "" || strings.HasPrefix(facts, "None carried:") || trimmed == "(none)" {
		return section
	}
	return strings.TrimRight(facts, "\n") + "\n\n" + section
}
