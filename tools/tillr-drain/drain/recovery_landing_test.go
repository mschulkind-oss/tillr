package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// Only the gate is a fixture. Landing, criterion verdicts, item-state changes,
// and lane cleanup go through the production processes in both paths.
type recoveryLandingSteps struct {
	*ProcessSteps
	t *testing.T
}

func (s *recoveryLandingSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", c.Worktree, "rev-parse", "--verify", c.HeadSHA+"^{tree}")
	cmd.Env = clearGitRepoEnv(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return GateOutcome{}, fmt.Errorf("gate tree for %s: %w", c.HeadSHA, err)
	}
	tree := strings.TrimSpace(string(out))
	payload := map[string]any{"verdict_id": "fixture-verdict", "plan_id": "fixture-plan", "registry_digest": "sha256:fixture", "base_sha": c.BaseSHA, "tree_sha": tree, "result": "pass", "checks": []any{}}
	raw, err := json.Marshal(payload)
	if err != nil {
		return GateOutcome{}, err
	}
	body, err := record.Encode(record.Envelope{RecordVersion: record.SupportedVersion, Kind: LegacyGateVerdictKind, ID: "fixture-verdict", Producer: record.Producer{System: record.System, Utility: "gate", Version: "0.1.0"}, CreatedAt: s.Now(), Payload: raw})
	if err != nil {
		return GateOutcome{}, err
	}
	path := filepath.Join(RunDir(s.Root, c.RunID), GateVerdictRecord)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return GateOutcome{}, err
	}
	if err := os.WriteFile(path, body, 0644); err != nil {
		return GateOutcome{}, err
	}
	err = appendJudgment(ctx, s.Store, GateVerdictKind, "run", c.RunID, payload, s.Now())
	return GateOutcome{Outcome: GatePassed}, err
}

var recoveryTools struct {
	once sync.Once
	root string
	err  error
}

func buildRecoveryLandingTools(t *testing.T) string {
	t.Helper()
	declareSiblingInputs(t)
	recoveryTools.once.Do(func() {
		root, err := os.MkdirTemp("", "recovery-landing-")
		if err != nil {
			recoveryTools.err = err
			return
		}
		registerSharedTempDir(root)
		for _, module := range []string{"tillr-land", "tillr-item"} {
			cmd := exec.Command("go", "build", "-o", filepath.Join(root, module), ".")
			cmd.Dir = filepath.Join("..", "..", module)
			if out, err := cmd.CombinedOutput(); err != nil {
				recoveryTools.err = fmt.Errorf("build %s: %w: %s", module, err, out)
				return
			}
		}
		recoveryTools.root = root
	})
	if recoveryTools.err != nil {
		t.Fatal(recoveryTools.err)
	}
	t.Setenv("PATH", recoveryTools.root+string(os.PathListSeparator)+os.Getenv("PATH"))
	return recoveryTools.root
}

func (p pendingTerminalFixture) recoveryLandingLoop(t *testing.T, root string) *Loop {
	t.Helper()
	l := p.replacement(t, &terminalSteps{})
	l.cfg.Steps = &recoveryLandingSteps{t: t, ProcessSteps: &ProcessSteps{
		Root: p.f.root, Store: p.f.storePath, LaneRoot: l.cfg.LaneRoot, Now: l.cfg.Now,
		ItemBin:        filepath.Join(root, "tillr-item"),
		LandProgram:    "tillr-loop land --store " + p.f.storePath + " --tillr-land " + filepath.Join(root, "tillr-land"),
		VerdictProgram: "tillr-loop verdict",
	}}
	return l
}

func TestExamineLandsRealFixtureWithTheLoopsRecords(t *testing.T) {
	root := buildRecoveryLandingTools(t)
	var baseline []string
	for _, manual := range []bool{false, true} {
		p := newPendingTerminalFixture(t, true, "")
		seedRefRun(t, p.f, "earlier-attempt", "item-a", 1)
		for _, ref := range []string{"refs/tillr/runs/earlier-attempt", "refs/tillr/runs/" + p.runID, "refs/tillr/held/item-a"} {
			runGit(t, p.f.root, "update-ref", ref, p.head)
		}
		runGit(t, p.f.root, "update-ref", "refs/tillr/recovery/operator", p.base)
		runGit(t, p.f.root, "update-ref", GreenRef, p.base)
		writeForkFile(t, filepath.Join(p.f.root, "sibling.txt"), "concurrent landing\n")
		runGit(t, p.f.root, "add", "sibling.txt")
		runGit(t, p.f.root, "commit", "-qm", "concurrent trunk change")
		l := p.recoveryLandingLoop(t, root)
		var result LoopResult
		var err error
		if manual {
			result, err = l.Examine(context.Background(), p.runID)
		} else {
			result, err = l.Run(context.Background())
		}
		if err != nil || result.Landed != 1 {
			t.Fatalf("manual=%v: %+v / %v", manual, result, err)
		}
		if content := runGit(t, p.f.root, "show", "main:base.txt"); content != "candidate" {
			t.Fatalf("not landed: %s", content)
		}
		refs := strings.Fields(runGit(t, p.f.root, "for-each-ref", "--format=%(refname)", "refs/tillr"))
		for _, ref := range refs {
			if ref != GreenRef && ref != "refs/tillr/held/item-a" && ref != "refs/tillr/recovery/operator" &&
				ref != pinRef("earlier-attempt") && !strings.HasPrefix(ref, "refs/tillr/trunk-history/") {
				t.Fatalf("drained queue left an obsolete ref: %s (all: %v)", ref, refs)
			}
		}
		if got := runGit(t, p.f.root, "rev-parse", pinRef("earlier-attempt")); got != p.head {
			t.Fatalf("unlanded earlier attempt pin = %s, want retained %s", got, p.head)
		}
		if err := exec.Command("git", "-C", p.f.root, "merge-base", "--is-ancestor", p.head, TrunkRef).Run(); err == nil {
			t.Fatalf("retained earlier attempt head %s is already on trunk", p.head)
		}
		if refExists(t, p.f, pinRef(p.runID)) {
			t.Fatalf("landed run pin %s was not swept after landing", pinRef(p.runID))
		}
		if got := runGit(t, p.f.root, "rev-parse", "refs/tillr/held/item-a"); got != p.head {
			t.Fatal("held ref changed")
		}
		if got := runGit(t, p.f.root, "rev-parse", "refs/tillr/recovery/operator"); got != p.base {
			t.Fatal("recovery ref changed")
		}
		runGit(t, p.f.root, "cat-file", "-e", p.head)
		if strings.Contains(runGit(t, p.f.root, "rev-list", TrunkRef), p.head) {
			t.Fatal("run commit is an ancestor: fixture did not squash")
		}
		var facts []string
		fixtureWrite(t, p.f, func(tx *store.Tx) error {
			var state, criteria, result, gated, landed string
			if err := tx.QueryRow(`SELECT state FROM items WHERE item_id='item-a'`).Scan(&state); err != nil {
				return err
			}
			if err := tx.QueryRow(`SELECT group_concat(state,',') FROM item_criteria WHERE item_id='item-a'`).Scan(&criteria); err != nil {
				return err
			}
			if err := tx.QueryRow(`SELECT result,gated_tree,landed_tree FROM landings WHERE run_id=?`, p.runID).Scan(&result, &gated, &landed); err != nil {
				return err
			}
			facts = []string{state, criteria, result, gated, landed}
			return nil
		})
		for _, e := range eventsAfter(t, p.f.storePath, 0) {
			switch e.kind {
			case GateVerdictKind, "land.landing", "item.verdict", examinationDoneKind:
				facts = append(facts, e.kind)
			}
		}
		if !manual {
			baseline = facts
		} else if !reflect.DeepEqual(facts, baseline) {
			t.Fatalf("recovery records %v != loop %v", facts, baseline)
		}
	}
}

type receiptRestartSteps struct {
	Steps
	p pendingTerminalFixture
	t *testing.T
}

func (s receiptRestartSteps) Verdict(ctx context.Context, c Candidate, verdict string) error {
	if state, owner := readLaneLease(s.t, s.p.f, c.LaneID); state != run.LaneStateLeased || owner != s.p.runID || c.RunID != owner {
		return fmt.Errorf("before verdict: lane %s state=%s owner=%s, want leased to %s", c.LaneID, state, owner, s.p.runID)
	}
	return s.Steps.Verdict(ctx, c, verdict)
}

func TestRestartAfterLandingReceiptBeforeSettlement(t *testing.T) {
	ctx := context.Background()
	root := buildRecoveryLandingTools(t)
	t.Log("fixed schedule (seed B1): candidate ready → gate → land → restart → reconcile pending → examine → reconcile twice")
	p := newPendingTerminalFixture(t, true, "")
	before := p.recoveryLandingLoop(t, root)
	var c Candidate
	fixtureRead(t, p.f, func(r *store.Reader) error {
		w, err := recoveryWork(r, p.runID)
		if err != nil {
			return err
		}
		if w.Candidate == nil {
			return fmt.Errorf("run %s has no recorded candidate", p.runID)
		}
		c = *w.Candidate
		return nil
	})
	tree := runGit(t, p.f.root, "rev-parse", p.head+"^{tree}")
	if gate, err := before.cfg.Steps.Gate(ctx, c); err != nil || gate.Outcome != GatePassed {
		t.Fatalf("gate: %+v / %v", gate, err)
	}
	out, err := before.cfg.Steps.Land(ctx, c)
	if err != nil || out.Result != LandLanded {
		t.Fatalf("land: %+v / %v", out, err)
	}
	// Stop at the process boundary: the receipt is durable, but no loop has
	// consumed the lander's answer or recorded the candidate's verdict.
	check := func(state string, verdicts int) {
		t.Helper()
		var receipts, publications, judgments int
		var got, tip, landed string
		fixtureRead(t, p.f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT i.state, l.trunk_after, l.landed_tree,
				(SELECT COUNT(*) FROM landings),
				(SELECT COUNT(*) FROM events WHERE kind='land.landing'),
				(SELECT COUNT(*) FROM events WHERE kind='item.verdict')
				FROM landings l JOIN items i ON i.item_id=l.item_id
				WHERE l.item_id=? AND l.run_id=? AND l.result='landed'`, c.ItemID, p.runID).
				Scan(&got, &tip, &landed, &receipts, &publications, &judgments)
		})
		if got != state || receipts != 1 || publications != 1 || judgments != verdicts {
			t.Fatalf("state=%s receipts=%d publications=%d verdicts=%d, want %s/1/1/%d", got, receipts, publications, judgments, state, verdicts)
		}
		trunk := runGit(t, p.f.root, "rev-parse", TrunkRef)
		if tip != out.TrunkAfter || landed != tree || trunk != tip || runGit(t, p.f.root, "rev-parse", trunk+"^{tree}") != tree {
			t.Fatalf("receipt %s/%s and trunk must match publication %s/%s", tip, landed, out.TrunkAfter, tree)
		}
	}
	check(StateInQueue, 0)
	l := p.recoveryLandingLoop(t, root)
	l.cfg.Steps = receiptRestartSteps{Steps: l.cfg.Steps, p: p, t: t}
	reconcile := func() {
		t.Helper()
		if err := l.reconcileLandedItems(ctx, l.cfg.Now()); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	check(StateInQueue, 0)
	assertCandidateRecordedNotDone(t, p.f.storePath, c.ItemID)
	result, err := l.Examine(ctx, p.runID)
	if err != nil || result.Landed != 1 {
		t.Fatalf("examine: %+v / %v", result, err)
	}
	check(StateLanded, 1)
	for replay := range 2 {
		t.Logf("reconciliation replay %d", replay+1)
		reconcile()
		check(StateLanded, 1)
		if state, owner := readLaneLease(t, p.f, c.LaneID); state != run.LaneStateIdle || owner != "" {
			t.Fatalf("after recovery: lane state=%s owner=%s", state, owner)
		}
	}
}

type maintenanceOverlapSteps struct {
	terminalSteps
	t           *testing.T
	f           refusalLoopFixture
	markerReady chan struct{}
	releaseLand chan struct{}
	loop        *Loop
}

func (s *maintenanceOverlapSteps) Land(_ context.Context, c Candidate) (LandOutcome, error) {
	before := runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	runGit(s.t, s.f.root, "commit", "--allow-empty", "-qm", "landed "+c.RunID)
	after := runGit(s.t, s.f.root, "rev-parse", TrunkRef)
	runGit(s.t, s.f.root, "update-ref", "refs/tillr/landed/"+c.RunID, after)
	close(s.markerReady)
	<-s.releaseLand
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO landings (landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after) VALUES (?,?,?,'fixture-verdict','landed',?,?,?,?)`,
			"landing-"+c.RunID, c.ItemID, c.RunID, c.BaseSHA, c.HeadSHA, before, after)
		return err
	})
	return LandOutcome{Result: LandLanded}, nil
}

func (s *maintenanceOverlapSteps) ItemState(_ context.Context, itemID, _, state string, _ ...item.WaitingOn) error {
	fixtureWrite(s.t, s.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state=?, updated_at=updated_at+1 WHERE item_id=?`, state, itemID)
		return err
	})
	return nil
}

func (s *maintenanceOverlapSteps) Sync(ctx context.Context) (SyncOutcome, error) {
	// Sync can enter only after Land releases the settlement lock. Wait for
	// the examination to queue its completion before the maintenance drain.
	s.loop.examinations.Wait()
	return s.terminalSteps.Sync(ctx)
}

func TestDrainedPassSweepsLandedMarkerCompletedDuringMaintenance(t *testing.T) {
	ctx := context.Background()
	p := newPendingTerminalFixture(t, true, "")
	markerReady := make(chan struct{})
	releaseLand := make(chan struct{})
	steps := &maintenanceOverlapSteps{
		t:           t,
		f:           p.f,
		markerReady: markerReady,
		releaseLand: releaseLand,
	}
	l := p.replacement(t, steps)
	steps.loop = l
	l.syncedSHA = p.base
	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("first pass: stop=%q err=%v", stop, err)
	}
	select {
	case <-markerReady:
	case <-time.After(hangGuard):
		t.Fatal("examination did not reach landing")
	}
	// Pass 2 starts trunk proof after the ref sweep. Release Land then,
	// before sync needs the settlement lock held by the landing.
	beforeProof := l.actors.TrunkProof.Runs.Load()
	passDone := make(chan struct{})
	var stop string
	var err error
	go func() {
		defer close(passDone)
		stop, err = l.pass(ctx, &result)
	}()
	waitForCondition(t, "pass 2 trunk proof", func() bool {
		return l.actors.TrunkProof.Runs.Load() > beforeProof
	})
	close(releaseLand)
	<-passDone
	if err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	for passes := 1; stop == ""; passes++ {
		if passes > 5 {
			t.Fatalf("loop did not drain after %d passes", passes)
		}
		stop, err = l.pass(ctx, &result)
		if err != nil {
			t.Fatalf("pass %d: %v", passes+2, err)
		}
	}
	if stop != StopQueueDrained || result.Landed != 1 {
		t.Fatalf("stop=%q landed=%d, want %q and 1", stop, result.Landed, StopQueueDrained)
	}
	marker := "refs/tillr/landed/" + p.runID
	if refExists(t, p.f, marker) {
		t.Fatalf("drained queue left an obsolete ref: %s", marker)
	}
}
