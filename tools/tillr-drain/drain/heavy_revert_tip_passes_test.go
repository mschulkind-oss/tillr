package drain

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr/store"
)

// landRemoval commits the removal of a file as a recorded repair landing on trunk.
func (h *revertHarness) landRemoval(item, name string) string {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.root, name)); err != nil {
		h.t.Fatal(err)
	}
	heavyGit(h.t, h.root, "add", "-A")
	heavyGit(h.t, h.root, "commit", "-qm", "fix: "+item)
	sha := heavyGit(h.t, h.root, "rev-parse", "HEAD")
	h.seq++
	if err := writeFixture(h.path, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO items(item_id,title,state,rank,updated_at) VALUES(?,?,?,?,0)`, item, item, StateInQueue, item); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ? AND state != ?`, StateLanded, item, StateLanded); err != nil {
			return err
		}
		return recordFixtureLanding(tx, item, "run-"+item, sha, h.seq)
	}); err != nil {
		h.t.Fatal(err)
	}
	return sha
}

func (h *revertHarness) itemState(itemID string) string {
	h.t.Helper()
	rows := h.query(`SELECT state FROM items WHERE item_id=?`, itemID)
	if len(rows) != 1 {
		h.t.Fatalf("item %s rows = %v, want 1", itemID, rows)
	}
	return rows[0]
}

// When a repair lands on trunk while an automatic revert's gate is running and makes the
// failing check pass on the new tip, the revert's gate is cancelled, the revert does not
// land, the reverted item stays landed, no fixer is filed, and a drain.revert event
// records that the tip already passes.
func TestHeavyRevertDroppedAndGateCancelledWhenRepairLandsDuringGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newRevertHarness(t, fileRed("a"))
	culprit := h.land("item-broke", "a", "broken\n")
	var repair string
	gateCancelled := false
	h.steps.onGateCtx = func(ctx context.Context, _ Candidate) (GateOutcome, error) {
		repair = h.landRemoval("item-repair", "a")
		select {
		case <-ctx.Done():
			gateCancelled = true
			return GateOutcome{}, ctx.Err()
		case <-time.After(3 * time.Second):
			return GateOutcome{Outcome: GatePassed}, nil
		}
	}
	r := heavyFixture(t, h.root, fileRed("a"))
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out, err := h.loop.revertLanding(ctx, culprit, culprit, []HeavyCheck{{CheckID: "unit", Result: "fail", Reads: []string{"a", "b"}}}, replay)
	if r.Lock != nil {
		r.Lock.Close()
	}
	if err != nil || out.Dropped == "" {
		t.Fatalf("revertLanding = (%+v, %v), want dropped", out, err)
	}
	if repair == "" {
		t.Fatal("repair landing never ran during the revert gate")
	}
	if !gateCancelled {
		t.Fatal("revert gate was not cancelled when repair landed and made the failing check pass on the new tip")
	}
	if trunk := heavyGit(t, h.root, "rev-parse", TrunkRef); trunk != repair {
		t.Fatalf("trunk = %s, want repair tip %s (revert must not land)", shortSHA(trunk), shortSHA(repair))
	}
	if got := h.itemState("item-broke"); got != StateLanded {
		t.Fatalf("item-broke state = %q, want %q", got, StateLanded)
	}
	if len(*h.steps.returned) != 0 {
		t.Fatalf("reverted item was returned despite dropped revert: %v", *h.steps.returned)
	}
	reverts := h.reverts()
	if len(reverts) != 1 || reverts[0].Result != "dropped" || reverts[0].Landing != culprit || reverts[0].Tip != culprit ||
		!strings.Contains(reverts[0].Reason, shortSHA(repair)) || !strings.Contains(reverts[0].Reason, "unit") || !strings.Contains(reverts[0].Reason, "already passes") {
		t.Fatalf("reverts = %+v, want one dropped event naming tip %s and unit", reverts, shortSHA(repair))
	}
	h.proof()
	if f := h.fixers(); len(f) != 0 {
		t.Fatalf("dropped revert filed fixers %v, want none", f)
	}
	if green := heavyGit(t, h.root, "rev-parse", GreenRef); green != repair {
		t.Fatalf("green pointer = %s, want %s", shortSHA(green), shortSHA(repair))
	}
}

// Even if a repair lands right as the revert's gate finishes (before the watcher ticks),
// the pre-landing check sees the moved tip already passes and drops the revert.
func TestHeavyRevertDroppedBeforeLandWhenRepairLandsAtGateEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newRevertHarness(t, fileRed("a"))
	culprit := h.land("item-broke", "a", "broken\n")
	var repair string
	h.steps.onGate = func(Candidate) {
		if repair == "" {
			repair = h.landRemoval("item-repair", "a")
		}
	}
	r := heavyFixture(t, h.root, fileRed("a"))
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out, err := h.loop.revertLanding(ctx, culprit, culprit, []HeavyCheck{{CheckID: "unit", Result: "fail", Reads: []string{"a", "b"}}}, replay)
	if err != nil || out.Dropped == "" {
		t.Fatalf("revertLanding = (%+v, %v), want dropped", out, err)
	}
	if repair == "" {
		t.Fatal("repair landing never ran during the revert gate")
	}
	if trunk := heavyGit(t, h.root, "rev-parse", TrunkRef); trunk != repair {
		t.Fatalf("trunk = %s, want repair tip %s (revert must not land)", shortSHA(trunk), shortSHA(repair))
	}
	if got := h.itemState("item-broke"); got != StateLanded {
		t.Fatalf("item-broke state = %q, want %q", got, StateLanded)
	}
	if len(*h.steps.returned) != 0 {
		t.Fatalf("reverted item was returned despite dropped revert: %v", *h.steps.returned)
	}
	reverts := h.reverts()
	if len(reverts) != 1 || reverts[0].Result != "dropped" || reverts[0].Landing != culprit ||
		!strings.Contains(reverts[0].Reason, shortSHA(repair)) || !strings.Contains(reverts[0].Reason, "already passes") {
		t.Fatalf("reverts = %+v, want one dropped event naming tip %s", reverts, shortSHA(repair))
	}
	if f := h.fixers(); len(f) != 0 {
		t.Fatalf("dropped revert filed fixers %v, want none", f)
	}
}

// When the trunk tip has already moved and passes the failing check before revertLanding
// even builds the revert commit, the revert is dropped without starting its gate.
func TestHeavyRevertDroppedBeforeGateWhenTipAlreadyPasses(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, fileRed("a"))
	culprit := h.land("item-broke", "a", "broken\n")
	repair := h.landRemoval("item-repair", "a")
	r := heavyFixture(t, h.root, fileRed("a"))
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out, err := h.loop.revertLanding(context.Background(), culprit, culprit, []HeavyCheck{{CheckID: "unit"}}, replay)
	if err != nil {
		t.Fatalf("revertLanding: %v", err)
	}
	if out.Reverted != "" || out.Refused != "" || !strings.Contains(out.Dropped, shortSHA(repair)) || !strings.Contains(out.Dropped, "already passes") {
		t.Fatalf("revertLanding = %+v, want Dropped naming %s", out, shortSHA(repair))
	}
	if len(*h.steps.gated) != 0 {
		t.Fatalf("revert gate ran despite tip already passing: %+v", *h.steps.gated)
	}
	if trunk := heavyGit(t, h.root, "rev-parse", TrunkRef); trunk != repair {
		t.Fatalf("trunk = %s, want repair tip %s", shortSHA(trunk), shortSHA(repair))
	}
	if got := h.itemState("item-broke"); got != StateLanded {
		t.Fatalf("item-broke state = %q, want %q", got, StateLanded)
	}
	reverts := h.reverts()
	if len(reverts) != 1 || reverts[0].Result != "dropped" || reverts[0].Landing != culprit {
		t.Fatalf("reverts = %+v, want one dropped event", reverts)
	}
}

// When a partial repair fixes only one of several failing checks on the new tip, the
// revert's gate is not cancelled and the revert still lands.
func TestHeavyRevertContinuesWhenPartialRepairLeavesOneCheckRed(t *testing.T) {
	t.Parallel()
	judge := func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		check := func(id, file string) HeavyCheck {
			res := "pass"
			if _, err := os.Stat(filepath.Join(dir, file)); err == nil {
				res = "fail"
			}
			return HeavyCheck{CheckID: id, Result: res, Reads: []string{file}}
		}
		switch only {
		case "unit-a":
			return []HeavyCheck{check("unit-a", "a")}, nil
		case "unit-b":
			return []HeavyCheck{check("unit-b", "b")}, nil
		default:
			return []HeavyCheck{check("unit-a", "a"), check("unit-b", "b")}, nil
		}
	}
	h := newRevertHarness(t, judge)
	h.loop.heavyState.RevertTipPoll = 10 * time.Millisecond
	if err := os.WriteFile(filepath.Join(h.root, "b"), []byte("broken-b\n"), 0644); err != nil {
		t.Fatal(err)
	}
	culprit := h.land("item-broke", "a", "broken-a\n")
	var partial string
	gateCancelled := false
	h.steps.onGateCtx = func(ctx context.Context, _ Candidate) (GateOutcome, error) {
		partial = h.landRemoval("item-partial", "a")
		select {
		case <-ctx.Done():
			gateCancelled = true
			return GateOutcome{}, ctx.Err()
		case <-time.After(80 * time.Millisecond):
			return GateOutcome{Outcome: GatePassed}, nil
		}
	}
	r := heavyFixture(t, h.root, judge)
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out, err := h.loop.revertLanding(context.Background(), culprit, culprit, []HeavyCheck{{CheckID: "unit-a", Result: "fail", Reads: []string{"a"}}, {CheckID: "unit-b", Result: "fail", Reads: []string{"b"}}}, replay)
	if err != nil || out.Reverted == "" {
		t.Fatalf("revertLanding = (%+v, %v), want reverted", out, err)
	}
	if partial == "" {
		t.Fatal("partial repair never ran during the revert gate")
	}
	if gateCancelled {
		t.Fatal("revert gate was cancelled even though unit-b still fails on the new tip")
	}
	reverts := h.reverts()
	if len(reverts) != 1 || reverts[0].Result != "reverted" || reverts[0].Landing != culprit {
		t.Fatalf("reverts = %+v, want one reverted event", reverts)
	}
}

// Reproduces the 2026-11-26 packed-refs.lock collision deterministically:
//  1. watchWG's tipChecksPass -> tryReuseProofWorktree runs git checkout --force --detach
//     via heavy.GitOutput(watchCtx, ...);
//  2. cancelWatch() cancels watchCtx while that git process holds <root>/.git/packed-refs.lock;
//  3. land.Land (pinHistory) then runs git update-ref -d refs/tillr/trunk-history/lost.
//
// With SIGTERM process-group cancellation in heavy.GitOutput, git unlinks packed-refs.lock
// before watchWG.Wait() returns so land.Land succeeds and records one reverted event.
func TestHeavyRevertCancelDuringCheckoutReleasesPackedRefsLock(t *testing.T) {
	t.Parallel()
	judge := func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
		check := func(id, file string) HeavyCheck {
			res := "pass"
			if _, err := os.Stat(filepath.Join(dir, file)); err == nil {
				res = "fail"
			}
			return HeavyCheck{CheckID: id, Result: res, Reads: []string{file}}
		}
		switch only {
		case "unit-a":
			return []HeavyCheck{check("unit-a", "a")}, nil
		case "unit-b":
			return []HeavyCheck{check("unit-b", "b")}, nil
		default:
			return []HeavyCheck{check("unit-a", "a"), check("unit-b", "b")}, nil
		}
	}
	h := newRevertHarness(t, judge)
	h.loop.heavyState.RevertTipPoll = 10 * time.Millisecond
	if err := os.WriteFile(filepath.Join(h.root, "b"), []byte("broken-b\n"), 0644); err != nil {
		t.Fatal(err)
	}
	culprit := h.land("item-broke", "a", "broken-a\n")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := scratchUnderDurable(t)
	armed := filepath.Join(bin, "armed")
	once := filepath.Join(bin, "once")
	inFIFO := filepath.Join(bin, "update-ref.in")
	outFIFO := filepath.Join(bin, "update-ref.out")
	if err := syscall.Mkfifo(inFIFO, 0600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(outFIFO, 0600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "-C" ] && [ "$3" = "checkout" ] && [ "$4" = "--force" ] && [ "$5" = "--detach" ] && [ -f %q ] && [ ! -f %q ]; then
	: > %q
	exec %q -C %q update-ref --stdin < %q > %q
fi
exec %q "$@"
`, armed, once, once, realGit, h.root, inFIFO, outFIFO, realGit)
	if err := writeForkSafe(filepath.Join(bin, "git"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	h.loop.cfg.ChildEnv = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}

	prepared := make(chan struct{})
	driverDone := make(chan error, 1)
	go func() {
		in, err := os.OpenFile(inFIFO, os.O_WRONLY, 0)
		if err != nil {
			driverDone <- err
			return
		}
		out, err := os.OpenFile(outFIFO, os.O_RDONLY, 0)
		if err != nil {
			_ = in.Close()
			driverDone <- err
			return
		}
		defer out.Close()
		if _, err := fmt.Fprintf(in, "start\ndelete %s\nprepare\n", GreenRef); err != nil {
			_ = in.Close()
			driverDone <- err
			return
		}
		sc := bufio.NewScanner(out)
		gotPrepare := false
		for sc.Scan() {
			if strings.TrimSpace(sc.Text()) == "prepare: ok" {
				gotPrepare = true
				break
			}
		}
		if !gotPrepare {
			_ = in.Close()
			driverDone <- fmt.Errorf("git update-ref --stdin exited before prepare: ok (%v)", sc.Err())
			return
		}
		close(prepared)
		// Wait for cancelWatch() to terminate git update-ref --stdin.
		for sc.Scan() {
		}
		_ = in.Close()
		if err := sc.Err(); err != nil {
			driverDone <- err
			return
		}
		driverDone <- nil
	}()

	h.steps.onGateCtx = func(_ context.Context, _ Candidate) (GateOutcome, error) {
		if err := os.WriteFile(armed, nil, 0600); err != nil {
			return GateOutcome{}, err
		}
		h.landRemoval("item-partial", "a")
		select {
		case <-prepared:
		case <-time.After(hangGuard):
			return GateOutcome{}, errors.New("timed out waiting for watchWG git to hold packed-refs.lock")
		}
		return GateOutcome{Outcome: GatePassed}, nil
	}

	r := heavyFixture(t, h.root, judge)
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out, err := h.loop.revertLanding(context.Background(), culprit, culprit, []HeavyCheck{{CheckID: "unit-a", Result: "fail", Reads: []string{"a"}}, {CheckID: "unit-b", Result: "fail", Reads: []string{"b"}}}, replay)
	awaitPipeDriver(t, driverDone, once, inFIFO, outFIFO)
	if err != nil || out.Reverted == "" {
		t.Fatalf("revertLanding = (%+v, %v), want reverted", out, err)
	}
	reverts := h.reverts()
	if len(reverts) != 1 || reverts[0].Result != "reverted" || reverts[0].Landing != culprit {
		t.Fatalf("reverts = %+v, want one reverted event", reverts)
	}
}

// Mirrors an early revert started while a slower proof check is still running: when a
// repair lands during the revert's gate, the gate is cancelled and the revert is dropped
// before the slow check ends, leaving the item landed and filing no fixer.
func TestHeavyEarlyRevertDroppedWhileProofContinues(t *testing.T) {
	t.Parallel()
	var h *revertHarness
	var culprit string
	first, seenDropped := true, false
	var procSteps *ProcessSteps
	earlyDir := scratchUnderDurable(t)
	h = newRevertHarness(t, func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		quick := HeavyCheck{CheckID: "quick", Result: "pass", Reads: []string{"a"}}
		if _, err := os.Stat(filepath.Join(dir, "a")); err == nil {
			quick.Result = "fail"
		}
		slow := HeavyCheck{CheckID: "slow", Result: "pass"}
		switch only {
		case "quick":
			return []HeavyCheck{quick}, nil
		case "slow":
			return []HeavyCheck{slow}, nil
		}
		if first {
			first = false
			earlyDone := make(chan struct{})
			go func() {
				defer close(earlyDone)
				h.loop.handleDetachedHeavyEarly(context.Background(), procSteps, earlyDir, heavyrun.HeavyEarlyRequest{
					RequestID:  "early-1",
					TipSHA:     culprit,
					LandingSHA: culprit,
					Checks:     []HeavyCheck{quick},
				})
			}()
			select {
			case <-earlyDone:
				ans, ok := heavyrun.ReadHeavyEarlyAnswer(earlyDir)
				if !ok || ans.Error != "" || ans.Outcome.Dropped == "" {
					return nil, fmt.Errorf("early answer = (%+v, %v), want dropped without error", ans, ok)
				}
				if rows := h.reverts(); len(rows) == 1 && rows[0].Result == "dropped" {
					seenDropped = true
				}
			case <-time.After(hangGuard):
				return nil, errors.New("timed out waiting for concurrent handleDetachedHeavyEarly to drop")
			}
		}
		return []HeavyCheck{quick, slow}, nil
	})
	checksDir := filepath.Join(h.root, "tools", "gate", "checks")
	if err := os.MkdirAll(checksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(checksDir, "quick.json"), `{"id":"quick","scope":"tree","tier":"heavy","reads":["a"]}`)
	heavyGit(t, h.root, "add", "tools/gate/checks/quick.json")
	heavyGit(t, h.root, "commit", "-qm", "chore: declare quick check")
	h.base = heavyGit(t, h.root, "rev-parse", TrunkRef)
	heavyGit(t, h.root, "update-ref", GreenRef, h.base)
	gateBin := executable(t, `if [ -e a ]; then
  printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"quick","result":"fail","reads":["a"]}]}}\n'
else
  printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"quick","result":"pass","reads":["a"]}]}}\n'
fi`)
	procSteps = &ProcessSteps{
		Root:         h.root,
		LaneRoot:     h.loop.cfg.LaneRoot,
		Store:        h.path,
		HeavyGateBin: gateBin,
	}
	h.loop.heavyState.RevertTipPoll = 10 * time.Millisecond
	culprit = h.land("item-broke", "a", "broken\n")
	var repair string
	gateCancelled := false
	h.steps.onGateCtx = func(ctx context.Context, _ Candidate) (GateOutcome, error) {
		repair = h.landRemoval("item-repair", "a")
		select {
		case <-ctx.Done():
			gateCancelled = true
			return GateOutcome{}, ctx.Err()
		case <-time.After(3 * time.Second):
			return GateOutcome{Outcome: GatePassed}, nil
		}
	}
	h.proof()
	if !seenDropped {
		t.Fatal("early revert was not dropped before the slow check finished")
	}
	if !gateCancelled {
		t.Fatal("early revert's gate was not cancelled when repair landed")
	}
	reverts := h.reverts()
	if len(reverts) != 1 || reverts[0].Result != "dropped" || reverts[0].Landing != culprit ||
		!strings.Contains(reverts[0].Reason, shortSHA(repair)) || !strings.Contains(reverts[0].Reason, "quick") {
		t.Fatalf("reverts = %+v, want one dropped event for %s naming %s and quick", reverts, shortSHA(culprit), shortSHA(repair))
	}
	if trunk := heavyGit(t, h.root, "rev-parse", TrunkRef); trunk != repair {
		t.Fatalf("trunk = %s, want repair tip %s", shortSHA(trunk), shortSHA(repair))
	}
	if got := h.itemState("item-broke"); got != StateLanded {
		t.Fatalf("item-broke state = %q, want %q", got, StateLanded)
	}
	if fixes := h.fixers(); len(fixes) != 0 {
		t.Fatalf("early dropped revert filed fixers %v, want none", fixes)
	}
	if green := heavyGit(t, h.root, "rev-parse", GreenRef); green != repair {
		t.Fatalf("green = %s, want repair tip %s", shortSHA(green), shortSHA(repair))
	}
}

func waitForGateStarted(t *testing.T, storePath, runID string) {
	t.Helper()
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		s, err := store.OpenRead(context.Background(), storePath)
		if err == nil {
			var count int
			qerr := s.ReadTx(context.Background(), func(r *store.Reader) error {
				return r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, GateStartedKind, runID).Scan(&count)
			})
			_ = s.Close()
			if qerr == nil && count > 0 {
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for gate.started for %s", runID)
}

func assertRevertGateStopped(t *testing.T, storePath, runID, wantItemID, wantReason string) {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()
	var started, verdicts, stopped int
	var reason, itemID, laneID string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, GateStartedKind, runID).Scan(&started); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='run' AND object_id=?`, GateVerdictKind, runID).Scan(&verdicts); err != nil {
			return err
		}
		return r.QueryRow(`SELECT count(*), COALESCE(MAX(json_extract(payload, '$.reason')), ''), COALESCE(MAX(json_extract(payload, '$.item_id')), ''), COALESCE(MAX(json_extract(payload, '$.lane_id')), '') FROM events WHERE kind=? AND object_type='run' AND object_id=?`, GateStoppedKind, runID).Scan(&stopped, &reason, &itemID, &laneID)
	}); err != nil {
		t.Fatalf("read store: %v", err)
	}
	if started != 1 || verdicts != 0 || stopped != 1 || reason != wantReason || itemID != wantItemID || laneID != "revert" {
		t.Fatalf("gate records for %s: started=%d verdicts=%d stopped=%d reason=%q item_id=%q lane_id=%q; want 1/0/1/%q/%q/revert",
			runID, started, verdicts, stopped, reason, itemID, laneID, wantReason, wantItemID)
	}
}

// When the loop drops an automatic revert whose detached ProcessSteps gate has started,
// the store records gate.stopped (with reason cancelled) and no gate.verdict.
func TestHeavyRevertDroppedDuringProcessGateRecordsGateStopped(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, fileRed("a"))
	h.loop.heavyState.RevertTipPoll = 10 * time.Millisecond
	culprit := h.land("item-broke", "a", "broken\n")

	ready := filepath.Join(t.TempDir(), "gate.ready")
	blockingGate := executable(t, "touch "+ready+"\nsleep 60\n")
	procSteps := &ProcessSteps{
		Store:       h.path,
		Root:        h.root,
		LaneRoot:    h.loop.cfg.LaneRoot,
		Now:         func() time.Time { return time.Now().UTC() },
		GateProgram: blockingGate,
	}

	var runID, repair string
	h.steps.onGateCtx = func(ctx context.Context, c Candidate) (GateOutcome, error) {
		runID = c.RunID
		done := make(chan struct{})
		go func() {
			defer close(done)
			waitForGateStarted(t, h.path, c.RunID)
			repair = h.landRemoval("item-repair", "a")
		}()
		out, err := procSteps.Gate(ctx, c)
		<-done
		return out, err
	}

	r := heavyFixture(t, h.root, fileRed("a"))
	replay := func(ctx context.Context, sha, id string) (bool, error) {
		return r.Replay(ctx, sha, id, "revert")
	}
	out, err := h.loop.revertLanding(context.Background(), culprit, culprit, []HeavyCheck{{CheckID: "unit", Result: "fail", Reads: []string{"a", "b"}}}, replay)
	if err != nil || out.Dropped == "" {
		t.Fatalf("revertLanding = (%+v, %v), want dropped", out, err)
	}
	if runID == "" || repair == "" {
		t.Fatalf("revert gate or repair did not run: runID=%q repair=%q", runID, repair)
	}
	reverts := h.reverts()
	if len(reverts) != 1 || reverts[0].Result != "dropped" || reverts[0].Landing != culprit {
		t.Fatalf("reverts = %+v, want one dropped event for %s", reverts, shortSHA(culprit))
	}
	assertRevertGateStopped(t, h.path, runID, RevertItemID(culprit), "cancelled")
}

// When a loop restart cancels an in-flight automatic revert gate and the revert is not
// resumed, the store records gate.stopped (with reason cancelled) and no gate.verdict.
func TestHeavyRevertRestartCancelRecordsGateStopped(t *testing.T) {
	t.Parallel()
	h := newRevertHarness(t, fileRed("a"))
	culprit := h.land("item-broke", "a", "broken\n")

	ready := filepath.Join(t.TempDir(), "gate.ready")
	blockingGate := executable(t, "touch "+ready+"\nsleep 60\n")
	procSteps := &ProcessSteps{
		Store:       h.path,
		Root:        h.root,
		LaneRoot:    h.loop.cfg.LaneRoot,
		Now:         func() time.Time { return time.Now().UTC() },
		GateProgram: blockingGate,
	}

	revertCtx, cancelRevert := context.WithCancel(context.Background())
	defer cancelRevert()

	var runID string
	h.steps.onGateCtx = func(ctx context.Context, c Candidate) (GateOutcome, error) {
		runID = c.RunID
		done := make(chan struct{})
		go func() {
			defer close(done)
			waitForGateStarted(t, h.path, c.RunID)
			cancelRevert()
		}()
		out, err := procSteps.Gate(ctx, c)
		<-done
		return out, err
	}

	_, err := h.loop.revertLanding(revertCtx, culprit, culprit, []HeavyCheck{{CheckID: "unit"}}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("revertLanding err = %v, want context.Canceled", err)
	}
	if runID == "" {
		t.Fatal("revert gate never started")
	}
	assertRevertGateStopped(t, h.path, runID, RevertItemID(culprit), "cancelled")
}

// awaitPipeDriver collects the result of a goroutine that opens the stand-in git's named
// pipes. The driver blocks in open until the armed stand-in git opens the other end, so a
// proof that returns without reaching the armed checkout would leave it, and the test,
// blocked. The stand-in creates once before it opens the pipes: when that file is absent
// the checkout was never reached, so the pipes are opened here to release the driver and
// the test fails at once. A driver that has not finished after hangGuard is released the
// same way.
func awaitPipeDriver(t *testing.T, driverDone <-chan error, once, inFIFO, outFIFO string) {
	t.Helper()
	if _, err := os.Stat(once); err == nil {
		select {
		case err := <-driverDone:
			if err != nil {
				t.Fatalf("update-ref driver: %v", err)
			}
			return
		case <-time.After(hangGuard):
			releasePipeDriver(inFIFO, outFIFO)
			<-driverDone
			t.Fatal("update-ref driver did not finish after the armed checkout ran")
		}
	}
	releasePipeDriver(inFIFO, outFIFO)
	<-driverDone
	t.Fatal("armed checkout was never reached: the stand-in git never opened the update-ref pipe")
}

// releasePipeDriver opens the far ends of both pipes so a driver blocked in open returns,
// then closes them so the driver sees end of input and exits.
func releasePipeDriver(inFIFO, outFIFO string) {
	in, err := os.OpenFile(inFIFO, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer in.Close()
	deadline := time.Now().Add(hangGuard)
	for time.Now().Before(deadline) {
		out, err := os.OpenFile(outFIFO, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			_ = out.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}
