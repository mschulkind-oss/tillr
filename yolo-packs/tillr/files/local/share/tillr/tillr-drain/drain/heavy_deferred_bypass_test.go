package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/heavycadence"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// writeRedRunDetail records a red heavy run proved at runSHA whose one check detail is detail.
func writeRedRunDetail(t *testing.T, root, runSHA, detail string) {
	t.Helper()
	dir, err := heavy.Directory(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := heavy.HeavyRun{BaseSHA: runSHA, TipSHA: runSHA, Result: "red", Checks: []heavy.HeavyCheck{{CheckID: "go-test", Result: "fail", Reads: []string{"go-input"}, Detail: detail}}}
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeDeferredRedRun records a red heavy run proved at runSHA whose check repair is deferred
// to the focused check passing on the advanced trunk at named.
func writeDeferredRedRun(t *testing.T, root, runSHA, named string) {
	t.Helper()
	writeRedRunDetail(t, root, runSHA, "repair deferred to proof of "+named[:12]+": the focused check passed on the advanced trunk")
}

// A red heavy run at P whose repair is deferred to advanced trunk tip A bypasses heavy_cadence
// once for A in this process. Moving on to B bypasses once for B; returning to A does not
// bypass again, even while the qualifying red result is still recorded.
func TestDeferredRepairBypassCadenceOncePerTipAcrossTips(t *testing.T) {
	ctx := context.Background()
	root, proved := heavyRepo(t)
	advanced := heavyCommit(t, root, "advanced")
	s, err := store.InitFixture(ctx, filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recordFixtureLandings(t, s.Path(), advanced)
	heavycadence.RecordRun(ctx, root, proved, "green", time.Now())
	var judged atomic.Int32
	steps := heavyTestSteps{judge: func(context.Context, string, string) ([]HeavyCheck, error) {
		judged.Add(1)
		// Leave the synthetic red check without a green watermark so this tests
		// the per-tip deferred trigger, not the all-checks-proved trigger.
		return []HeavyCheck{{CheckID: "proof-suite", Result: "pass"}}, nil
	}}
	var log strings.Builder
	l := &Loop{
		gatePolicy: GatePolicy{LandingStrategy: "after-merge", HeavyCadence: testbudgets.HeavyCadencePolicy{IntervalMinutes: 120}},
		cfg:        LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: &log},
	}
	writeDeferredRedRun(t, root, proved, advanced)
	if due, _ := l.heavyCadenceDue(ctx, advanced); due {
		t.Fatal("fixture must sit inside the cadence window so only the bypass can start the proof")
	}
	if !l.deferredRepairOwed(ctx, advanced) {
		t.Fatal("red run deferred to the advanced tip is not owed a bypass")
	}
	if err := l.startHeavy(ctx, advanced); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if got := judged.Load(); got != 1 {
		t.Fatalf("judge ran %d times for the deferred tip A, want 1; log=%s", got, log.String())
	}
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != advanced {
		t.Fatalf("green=%s, want advanced tip %s; log=%s", got, advanced, log.String())
	}
	// Restore the qualifying red result: A's bypass is spent, so A is not owed again.
	writeDeferredRedRun(t, root, proved, advanced)
	if l.deferredRepairOwed(ctx, advanced) {
		t.Fatal("bypass already spent for tip A must not be owed again")
	}
	// B is a later trunk tip the red result does not name: the earlier deferral to A earns B nothing.
	further := heavyCommit(t, root, "further")
	if l.deferredRepairOwed(ctx, further) {
		t.Fatal("a later tip the red result does not name must not earn a bypass")
	}
	if err := l.startHeavy(ctx, further); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if got := judged.Load(); got != 1 {
		t.Fatalf("judge ran %d times for tip B without a red run naming it, want 1; log=%s", got, log.String())
	}
	// A red run that names B gives B its own single bypass.
	writeDeferredRedRun(t, root, proved, further)
	if !l.deferredRepairOwed(ctx, further) {
		t.Fatal("red run deferred to tip B is not owed a bypass")
	}
	if err := l.startHeavy(ctx, further); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	if got := judged.Load(); got != 2 {
		t.Fatalf("judge ran %d times after tip B, want 2; log=%s", got, log.String())
	}
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != further {
		t.Fatalf("green=%s, want tip B %s; log=%s", got, further, log.String())
	}
	// Back on A, named by no red run now: no bypass.
	writeDeferredRedRun(t, root, proved, advanced)
	if l.deferredRepairOwed(ctx, advanced) {
		t.Fatal("tip A is spent and no longer named; it must not bypass cadence again")
	}
}

// The follow-up path of a finished detached proof spends the same once-per-tip bypass as
// startHeavy: the first claim for a named tip wins, every later claim for it loses.
func TestDeferredRepairBypassClaimOncePerTip(t *testing.T) {
	ctx := context.Background()
	root, proved := heavyRepo(t)
	tip := heavyCommit(t, root, "advanced")
	l := &Loop{cfg: LoopConfig{Root: root}}
	if l.claimDeferredBypass(ctx, tip) {
		t.Fatal("no red run names the tip, so there is no bypass to claim")
	}
	writeDeferredRedRun(t, root, proved, tip)
	if !l.claimDeferredBypass(ctx, tip) {
		t.Fatal("first claim for the named tip must succeed")
	}
	if l.claimDeferredBypass(ctx, tip) {
		t.Fatal("second claim for the same tip must fail")
	}
	if l.deferredRepairOwed(ctx, tip) {
		t.Fatal("a claimed tip must not be owed again")
	}
}

// Only the focused-check-passed-on-advanced-trunk deferral owes a bypass. Other recognized
// deferral reasons, green runs and plain failures owe none.
func TestDeferredRepairBypassNeedsProvedPassReason(t *testing.T) {
	ctx := context.Background()
	root, proved := heavyRepo(t)
	tip := heavyCommit(t, root, "advanced")
	l := &Loop{cfg: LoopConfig{Root: root}}
	writeDeferredRedRun(t, root, proved, tip)
	if !l.deferredRepairOwed(ctx, tip) {
		t.Fatal("red run deferred to the tip is not owed a bypass")
	}
	for _, reason := range []string{"trunk was rewritten", "newer commits touched a declared input"} {
		writeRedRunDetail(t, root, proved, "repair deferred to proof of "+tip[:12]+": "+reason)
		if l.deferredRepairOwed(ctx, tip) {
			t.Fatalf("repair deferred with reason %q must not owe a bypass", reason)
		}
	}
	writeDeferredRedRun(t, root, proved, proved)
	if l.deferredRepairOwed(ctx, tip) {
		t.Fatal("repair deferred to the commit the red run itself proved must not owe a bypass")
	}
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	green, _ := json.Marshal(heavy.HeavyRun{BaseSHA: proved, TipSHA: proved, Result: "green", Checks: []heavy.HeavyCheck{{CheckID: "go-test", Result: "green", Detail: "repair deferred to proof of " + tip[:12] + ": the focused check passed on the advanced trunk"}}})
	if err := os.WriteFile(filepath.Join(dir, "heavy.json"), green, 0o644); err != nil {
		t.Fatal(err)
	}
	if l.deferredRepairOwed(ctx, tip) {
		t.Fatal("a green run owes no bypass")
	}
	writeRedRunDetail(t, root, proved, "plain failure")
	if l.deferredRepairOwed(ctx, tip) {
		t.Fatal("a red run without a deferred repair owes no bypass")
	}
}

func TestDeferredRepairBypassRequiresEveryRedCheckProved(t *testing.T) {
	ctx := context.Background()
	root, proved := heavyRepo(t)
	tip := heavyCommit(t, root, "advanced")
	l := &Loop{cfg: LoopConfig{Root: root}}
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	note := "repair deferred to proof of " + tip[:12] + ": the focused check passed on the advanced trunk"
	run := heavy.HeavyRun{TipSHA: proved, Result: "red", Checks: []heavy.HeavyCheck{
		{CheckID: "a", Result: "fail", Detail: note},
		{CheckID: "b", Result: "fail"},
	}}
	for _, allProved := range []bool{false, true} {
		if allProved {
			run.Checks[1].Detail = note
		}
		raw, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "heavy.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if got := l.deferredRepairOwed(ctx, tip); got != allProved {
			t.Fatalf("deferredRepairOwed = %v, want %v", got, allProved)
		}
	}
}
