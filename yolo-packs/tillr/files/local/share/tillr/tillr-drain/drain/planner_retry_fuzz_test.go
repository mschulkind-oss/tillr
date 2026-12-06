package drain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// FuzzPlannerRetryMoverTotality drives sequences of run endings, conflict states, hold
// reasons and item states through the planner's answer (`Why`, which runs `Plan`) and the
// retry validator (`AuthorizeRetry`), and checks after every step that the two never
// disagree about who moves a held item:
//
//   - when `why` holds a non-terminal item for the owner or the whale and names a retry as
//     the move, the retry validator accepts a retry of some run the operator can name;
//   - when the retry validator refuses a non-terminal item because "the loop moves", the
//     planner shows a mover: an executable dispatch, a wait on the loop's own settlement
//     or seats, or a hold that names the command that moves it, never a bare hold for the
//     owner or the whale (the 0-mover deadlock of Consumer Bug #23, a boundary-scope-escape hold
//     naming the owner while retry said the loop moves).
//
// The input is read two bytes per step (an operation, then its argument), so a saved
// corpus entry is a short byte string. Everything runs on the drain's ordinary test
// fixture: a store, no worker process and no network. The loop's settlement of an ended
// design run runs before each check, because a pass settles before it plans.
func FuzzPlannerRetryMoverTotality(f *testing.F) {
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		h := newMoverHarness(t)
		for step := 0; step+1 < len(data) && step < 2*moverMaxSteps; step += 2 {
			desc := h.apply(data[step], data[step+1])
			h.check(desc)
			if h.finished {
				// A finished item refuses every later write, so the sequence ends here.
				break
			}
		}
	})
}

const moverMaxSteps = 12

// moverEndings are the endings of a finished run the fuzzer chooses between: a normal exit
// that wrote no refusal, each refusal step that holds or returns an item, and the endings
// that leave no refusal at all.
var moverEndings = []string{"none", RefusalFence, RefusalNoOp, RefusalGate, RefusalPlanWrong, RefusalReportMissing, "orphaned", "reclaimed", "infrastructure"}

// moverConflicts are the conflict states the fuzzer chooses between: status and waiter.
var moverConflicts = []struct{ status, waiting string }{
	{"raised", "design"},
	{"awaiting", "design"},
	{"whale", "whale"},
	{"owner", "owner"},
	{"raised", "whale"},
	{"owner", "design"},
}

// moverNodeOutcomes are the outcomes a workflow node records for its run that hold an item.
var moverNodeOutcomes = []string{"refused", "failed", "fault", "unjudged", "repeating-call"}

// moverFaults are fault holds the fuzzer can record on the item.
var moverFaults = []string{ReasonSettleFailed, ReasonStageFailed, ReasonAdapterRefused, ReasonPreserveFailed}

type moverHarness struct {
	t         *testing.T
	f         refusalLoopFixture
	l         *Loop
	runs      int
	lastRun   string
	questions QuestionSource
	finished  bool
	// namedDesign is set once a conflict has named a design run.
	namedDesign bool
	nodeRuns    int
	nodeRunIDs  map[string]bool
}

func newMoverHarness(t *testing.T) *moverHarness {
	t.Helper()
	f, l := designConflictFixture(t)
	l.cfg.Policy.Seats["build"], l.cfg.Policy.Seats["classify"] = "fixture", "fixture"
	h := &moverHarness{t: t, f: f, l: l, runs: 1, lastRun: "run-item-a-a1", nodeRunIDs: map[string]bool{}}
	h.questions = vantage.Preloaded(f.root, vantage.ParseIndex([]byte(`{"index": {"documents": []}}`), "fuzz-index"))
	return h
}

func (h *moverHarness) apply(op, arg byte) string {
	h.t.Helper()
	ctx := context.Background()
	switch op % 8 {
	case 0:
		ending := moverEndings[int(arg)%len(moverEndings)]
		h.endRun(ending)
		return "end-run " + ending
	case 1:
		c := moverConflicts[int(arg)%len(moverConflicts)]
		h.setConflict(c.status, c.waiting, arg&0x80 != 0)
		return fmt.Sprintf("conflict %s/%s design-run=%v", c.status, c.waiting, arg&0x80 != 0 || c.status == "owner")
	case 2:
		reason := moverFaults[int(arg)%len(moverFaults)]
		if err := h.l.holdItemFault(ctx, Candidate{ItemID: "item-a", RunID: h.lastRun, LaneID: "lane-1"}, reason, "fuzz fault"); err != nil {
			// A refused fault write is an ordinary answer (the item may be finished).
			return "fault " + reason + " refused"
		}
		return "fault " + reason
	case 3:
		state := []string{StateInQueue, StateBlocked, "landed", "closed"}[int(arg)%4]
		h.setItemState(state)
		return "item-state " + state
	case 4:
		h.missingDependency(arg&1 == 0)
		return fmt.Sprintf("dependency-doc broken=%v", arg&1 == 0)
	case 5:
		outcome := moverNodeOutcomes[int(arg)%len(moverNodeOutcomes)]
		node := []string{"build", "design", "classify"}[int(arg>>4)%3]
		h.nodeOutcome(node, outcome)
		return fmt.Sprintf("node %s %s", node, outcome)
	case 6:
		h.attachWorkflow()
		return "workflow attached"
	default:
		if err := h.l.settleUnansweredDesignRuns(ctx); err != nil {
			h.t.Fatalf("settling design runs: %v", err)
		}
		return "settle"
	}
}

func (h *moverHarness) endRun(ending string) {
	h.t.Helper()
	h.runs++
	runID := fmt.Sprintf("run-item-a-a%d", h.runs)
	now := h.l.cfg.Now()
	state, cause, exit := run.StateExited, run.EndNormalExit, countPtr(0)
	switch ending {
	case "orphaned", "reclaimed":
		state, cause, exit = run.StateTimedOut, run.EndLeaseReclaimed, nil
	case "infrastructure":
		exit = countPtr(4)
	}
	rec := run.Record{RunID: runID, ItemID: "item-a", LaneID: "lane-1", Backend: "fixture", State: state, ExitCode: exit, StartedAt: now.Add(time.Duration(h.runs) * time.Second).Format(time.RFC3339), FinishedAt: now.Add(time.Duration(h.runs) * time.Second).Format(time.RFC3339), EndCause: cause, ArtifactRefs: []run.ArtifactRef{}}
	fixtureWrite(h.t, h.f, func(tx *store.Tx) error {
		if err := applyTerminal(tx, rec); err != nil {
			return err
		}
		switch ending {
		case "none", "reclaimed", "infrastructure":
			return nil
		case "orphaned":
			return appendEffect(tx, loopOrphanedKind, runID, struct{}{}, now)
		}
		return appendEffect(tx, RefusalKind, runID, refusalPayload{Step: ending, ItemID: "item-a", LaneID: "lane-1"}, now)
	})
	h.lastRun = runID
}

// nodeOutcome records a workflow node's outcome for the latest run, as the loop does when a
// node ends: the row the planner reads to hold an item on the node's refusal or failure.
func (h *moverHarness) nodeOutcome(node, outcome string) {
	h.t.Helper()
	if h.nodeRunIDs[h.lastRun] {
		// A run carries one node row, so a further outcome is a further run's.
		h.endRun("none")
	}
	h.nodeRunIDs[h.lastRun] = true
	h.nodeRuns++
	fixtureWrite(h.t, h.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO node_runs(item_id,attempt,node_id,run_id,outcome) VALUES('item-a',?,?,?,?)`, h.nodeRuns, node, h.lastRun, outcome)
		return err
	})
}

// attachWorkflow commits a two-node workflow and gives item-a that workflow, so a node's
// recorded outcome holds the item the way a workflow item's does.
func (h *moverHarness) attachWorkflow() {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Join(h.f.root, "config/tillr/workflows"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	writeForkFile(h.t, filepath.Join(h.f.root, "config/tillr/workflows/ro-test@v1.json"), `{
  "name": "ro-test",
  "version": 1,
  "stages": [
    {"id": "classify", "seat": "classify", "kind": "agent", "access": "read_only"},
    {"id": "build", "seat": "build", "kind": "agent", "access": "write"}
  ],
  "edges": [{"from_node": "classify", "to_node": "build"}]
}`)
	runGit(h.t, h.f.root, "add", "config")
	runGit(h.t, h.f.root, "commit", "--allow-empty", "-qm", "add workflow")
	fixtureWrite(h.t, h.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow = 'ro-test@v1' WHERE item_id = 'item-a'`)
		return err
	})
}

// designRun ends a design run of item-a and answers its id: a design run is a run of its
// own, never the build run a fence refusal ended.
func (h *moverHarness) designRun() string {
	h.t.Helper()
	last := h.lastRun
	h.endRun("none")
	id := h.lastRun
	h.lastRun = last
	return id
}

func (h *moverHarness) setConflict(status, waiting string, naming bool) {
	h.t.Helper()
	design := ""
	// An owner conflict always names the design run that raised it (design_repeat.go), so
	// the harness never writes one without it.
	if naming || status == "owner" {
		design = h.designRun()
		h.namedDesign = true
	}
	fixtureWrite(h.t, h.f, func(tx *store.Tx) error {
		cs, err := item.ReadConflicts(tx.Reader())
		if err != nil {
			return err
		}
		c, ok := cs["item-a"]
		if !ok {
			c = item.Conflict{ConflictID: "conflict-run-item-a-a1", ItemID: "item-a", RunID: "run-item-a-a1", BodyRef: "briefs/item-a.md", Text: "# run report\nthe block cannot be met", BlockedCriteria: []string{"c1"}}
		}
		// Only a retry that raises the conflict again clears the design run it names; a
		// decision to the owner or the whale keeps it.
		if design == "" && status != "raised" {
			design = c.DesignRunID
		}
		c.Status, c.WaitingOn, c.DesignRunID = status, waiting, design
		return item.RecordConflict(tx, c, h.l.cfg.Now())
	})
}

func (h *moverHarness) setItemState(state string) {
	h.t.Helper()
	h.finished = state == "landed" || state == "closed"
	fixtureWrite(h.t, h.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-a'`, state)
		return err
	})
}

// missingDependency gives item-a a design document whose depends-on names a document that
// does not exist, so the planner can hold or dispatch it as dependency-target-missing.
func (h *moverHarness) missingDependency(broken bool) {
	h.t.Helper()
	const doc = "docs/design/broken.md"
	if err := os.MkdirAll(filepath.Join(h.f.root, "docs/design"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	body := "---\nstage: DESIGN\n---\n# Broken\n"
	deps := `[]`
	if broken {
		body = "---\nstage: DESIGN\ndepends-on:\n  - missing.md#OQ-1\n---\n# Broken\n"
		deps = `[{"raw": "./missing.md#OQ-1", "target": "docs/design/missing.md", "fragment": "OQ-1"}]`
	}
	writeForkFile(h.t, filepath.Join(h.f.root, doc), body)
	runGit(h.t, h.f.root, "add", "docs")
	runGit(h.t, h.f.root, "commit", "--allow-empty", "-qm", "add broken doc")
	fixtureWrite(h.t, h.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET design_doc = ? WHERE item_id = 'item-a'`, doc)
		return err
	})
	raw := `{"index": {"documents": [{"path": "` + doc + `", "stage": "DESIGN", "dependsOn": ` + deps + `, "questions": []}]}}`
	h.questions = vantage.Preloaded(h.f.root, vantage.ParseIndex([]byte(raw), "fuzz-index"))
}

var errMoverRollback = errors.New("mover fuzz: roll back the probe")

// probeRetry asks the retry validator to authorize a retry of runID for item-a and rolls
// the write back, so the probe never changes the state the next step builds on.
func (h *moverHarness) probeRetry(runID string) error {
	h.t.Helper()
	s, err := store.Open(context.Background(), h.f.storePath, false)
	if err != nil {
		h.t.Fatal(err)
	}
	defer s.Close()
	var refused error
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, refused = AuthorizeRetry(context.Background(), tx, RetryRequest{ItemID: "item-a", RunID: runID, By: "the owner", Why: "fuzz probe", At: h.l.cfg.Now().Add(time.Hour)})
		return errMoverRollback
	})
	if err != nil && !errors.Is(err, errMoverRollback) {
		h.t.Fatalf("probing the retry validator: %v", err)
	}
	return refused
}

// namedRuns answers the runs an operator can name in a retry of item-a: every finished run
// of the item, newest first, since the retry face takes any run id the operator types.
func (h *moverHarness) namedRuns(r *store.Reader) []string {
	rows, err := r.Query(`SELECT run_id FROM runs WHERE item_id = 'item-a' AND state IN (?, ?, ?) ORDER BY started_at DESC, event_seq DESC, rowid DESC`, run.StateExited, run.StateFailedToStart, run.StateTimedOut)
	if err != nil {
		h.t.Fatalf("listing runs: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			h.t.Fatalf("reading a run: %v", err)
		}
		out = append(out, id)
	}
	return out
}

func moverLoopMoves(err error) bool {
	return err != nil && strings.Contains(err.Error(), "the loop moves")
}

// moverExecutable reports whether a decision starts work the loop can carry out.
func moverExecutable(d Decision) bool {
	return (d.Action == ActionDispatch || d.Action == ActionRetry) && d.RunRequest != nil
}

func (h *moverHarness) check(desc string) {
	h.t.Helper()
	ctx := context.Background()
	// A pass settles an ended design run before it plans.
	if err := h.l.settleUnansweredDesignRuns(ctx); err != nil {
		h.t.Fatalf("%s: settling design runs: %v", desc, err)
	}
	s := openFixture(h.t, h.f.storePath)
	defer s.Close()
	var row *WhyRow
	var runs []string
	var terminal bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		lanes := h.l.cfg.Lanes
		answer, err := Why(r, Pass{Root: h.f.root, StorePath: h.f.storePath, Now: h.l.cfg.Now().Format("2006-01-02T15:04:05Z07:00"), AvailableLanes: &lanes, ItemWorktrees: true}, h.l.cfg.Policy, h.questions)
		if err != nil {
			return err
		}
		for i := range answer.Rows {
			if answer.Rows[i].ItemID == "item-a" {
				row = &answer.Rows[i]
			}
		}
		runs = h.namedRuns(r)
		terminal = refuseTerminalItem(r, "item-a", "fuzz") != nil
		return nil
	}); err != nil {
		h.t.Fatalf("%s: why: %v", desc, err)
	}
	if row == nil || terminal {
		return
	}
	h.t.Logf("after %s: %s %s reason=%q class=%q mover=%.60q", desc, row.Decision.Action, row.State, row.Reason, row.Class, row.Mover)
	forOwnerOrWhale := row.Class == "needs you" || strings.Contains(row.Mover, "owner") || strings.Contains(row.Mover, "whale")
	advertisesRetry := strings.Contains(row.Mover, "tillr drain retry")
	var refusals []error
	accepted := false
	for _, runID := range runs {
		if err := h.probeRetry(runID); err == nil {
			accepted = true
		} else {
			refusals = append(refusals, err)
		}
	}
	if forOwnerOrWhale && advertisesRetry && len(runs) > 0 && !accepted {
		for _, err := range refusals {
			if moverLoopMoves(err) {
				h.t.Fatalf("after %s: why holds item-a for %q (%s: %s / %s) naming a retry, but the retry validator refuses every run %v: %v", desc, row.Mover, row.Reason, row.Class, row.Where, runs, refusals)
			}
		}
	}
	for _, err := range refusals {
		if moverLoopMoves(err) && !moverExecutable(row.Decision) && forOwnerOrWhale && !strings.Contains(row.Mover, "tillr ") {
			h.t.Fatalf("after %s: the retry validator refuses because the loop moves (%v), but the planner holds the item for someone else, offers no executable dispatch and names no command: action %q reason %q class %q mover %q", desc, err, row.Decision.Action, row.Decision.Reason, row.Class, row.Mover)
		}
	}
}

// TestRetryAcceptsADesignRunWhoseConflictWaitsOnTheWhale pins the 0-mover deadlocks the
// fuzzer found: a conflict handed to the whale (or raised and waiting on the whale) after a
// named design run is held for that mover, so the retry face accepts the named design run
// instead of answering "the loop moves".
func TestRetryAcceptsADesignRunWhoseConflictWaitsOnTheWhale(t *testing.T) {
	for _, c := range []struct{ name, status, waiting string }{
		{"whale-status", "whale", "whale"},
		{"raised-waiting-on-whale", "raised", "whale"},
		{"awaiting-waiting-on-owner", "awaiting", "owner"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newMoverHarness(t)
			h.setConflict("raised", "design", true)
			design := h.lastRun
			h.setConflict(c.status, c.waiting, c.status == "raised")
			var named string
			s := openFixture(t, h.f.storePath)
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				cs, err := item.ReadConflicts(r)
				if err != nil {
					return err
				}
				runs, err := desk.DesignRunsOf(r, "item-a")
				if err != nil {
					return err
				}
				if id := cs["item-a"].DesignRunID; runs[id] {
					named = id
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if named == "" {
				t.Fatalf("fixture: no design run named (last run %s)", design)
			}
			if err := h.probeRetry(named); err != nil {
				t.Fatalf("retry of design run %s refused with the conflict %s/%s: %v", named, c.status, c.waiting, err)
			}
			if design != named {
				err := h.probeRetry(design)
				if err == nil || moverLoopMoves(err) || !strings.Contains(err.Error(), named) {
					t.Fatalf("retry of older design run %s with conflict %s/%s naming %s = %v, want refusal naming %s", design, c.status, c.waiting, named, err, named)
				}
			}
		})
	}
}
