package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/holdrules"
	"github.com/mschulkind-oss/tillr-drain/internal/invariants"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// policyProbe is a passing input-change probe, which qualifies as a recovery for a repeat.
func policyProbe(digest string) policy.BackendProbePayload {
	return policy.BackendProbePayload{Success: true, Actor: policy.ProbeActorDrain, Trigger: policy.ProbeTriggerInputChange, InputsDigest: digest}
}

// passAdmissionReasons are the reasons the hold-lifecycle rationales name, plus trunk-rewritten,
// which the hold rules know and no rationale names. An infrastructure repeat with no recorded
// backend has nothing to wait for, so the pass admits it like the others.
var passAdmissionReasons = []string{
	ReasonResumeFailed, ReasonSettleFailed, ReasonInfrastructureRepeat, "exec-setup-refused", "complete-item-declined",
	"gate-stalled", "gate-harness-error", "installed-gate-fault", "candidate-record-mismatch",
	"land-harness-error", "land-record-missing",
	"verify-triage", "adapter-refused", "stage-failed", "run-release-failed",
	"stale-base",
	"preserve-failed", "decision-collision", "host-boundary-violation",
	"trunk-rewritten",
}

// raiseUnlinked raises f while the loop does not land work, so the fault is held and no
// investigation is filed; the per-pass step then admits it once landing is back on.
func raiseUnlinked(t *testing.T, f refusalLoopFixture, l *Loop, fault ItemFault) {
	t.Helper()
	l.nonLanding = true
	defer func() { l.nonLanding = false }()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, fault)
		return err
	})
	if got, ok := faultOf(t, f, fault.ItemID); !ok || got.ClearKind == "item" {
		t.Fatalf("unlinked raise of %s = %+v (%v), want an unlinked active hold", fault.Reason, got, ok)
	}
}

// planEntryFor returns the plan entry for itemID whatever its action. Admission also plans the
// investigation item it files, so tests read the faulted item's entry by id.
func planEntryFor(t *testing.T, l *Loop, itemID string) plannedApplication {
	t.Helper()
	for _, p := range mustPlan(t, l) {
		if p.decision.ItemID == itemID {
			return p
		}
	}
	t.Fatalf("no plan entry for %s", itemID)
	return plannedApplication{}
}

func passStep(t *testing.T, l *Loop) {
	t.Helper()
	if err := l.retryItemFaultAdmissions(context.Background()); err != nil {
		t.Fatalf("per-pass admission: %v", err)
	}
}

// investigationOpen reports whether the item is still unfinished in the store.
func investigationOpen(t *testing.T, f refusalLoopFixture, id string) bool {
	t.Helper()
	var state string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state)
	})
	return !itemmeta.IsFinished(state)
}

// assertAdmittedTo checks one admitted fault: linked to an open investigation, held by the drain
// with one blocked_by edge to it, and its request says to ask the owner when the rule names one.
func assertAdmittedTo(t *testing.T, f refusalLoopFixture, itemID, reason string) string {
	t.Helper()
	got, ok := faultOf(t, f, itemID)
	if !ok || got.Reason != reason {
		t.Fatalf("%s: active fault = %+v (%v), want %s", itemID, got, ok, reason)
	}
	inv := investigationOf(t, f, itemID)
	if got.AdmissionError != "" {
		t.Fatalf("%s: admission error %q left on an admitted fault", itemID, got.AdmissionError)
	}
	if !investigationOpen(t, f, inv) {
		t.Fatalf("%s: investigation %s is finished, want open", itemID, inv)
	}
	if movers := holdMoverFor(t, f, itemID); len(movers) != 1 || movers[0] != "drain" {
		t.Fatalf("%s: hold movers %v, want [drain]", itemID, movers)
	}
	if n := edgeCount(t, f, itemID, inv); n != 1 {
		t.Fatalf("%s: blocked_by edges to %s = %d, want 1", itemID, inv, n)
	}
	if holdrules.For(reason).HandlerID == "rung:owner:decision" {
		var words string
		fixtureRead(t, f, func(r *store.Reader) error {
			return r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, inv).Scan(&words)
		})
		if !strings.Contains(words, "ask the owner a question with its options") {
			t.Fatalf("%s: owner-decision investigation words do not ask the owner: %q", reason, words)
		}
	}
	return inv
}

// edgeCount counts the blocked_by edges from id to blocker.
func edgeCount(t *testing.T, f refusalLoopFixture, id, blocker string) (n int) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id=? AND blocked_by=? AND kind='blocked_by'`, id, blocker).Scan(&n)
	})
	return n
}

// investigationCount counts the investigation items filed under a cause key prefix.
func investigationCount(t *testing.T, f refusalLoopFixture, prefix string) (n int) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM request_words WHERE dedup_key LIKE ?`, prefix+"%").Scan(&n)
	})
	return n
}

// TestConsumerRepoFaultAdmissionEscalatesWithoutFilingCode checks D-OD8 for a consumer repo:
// fault admission stays visible, does not file a drain-hold item or edge, and emits one alert.
func TestConsumerRepoFaultAdmissionEscalatesWithoutFilingCode(t *testing.T) {
	f, l := passFixture(t, "item-consumer")
	makeConsumerRepoFixture(t, f)
	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-consumer", RunID: "run-consumer", LaneID: "lane-1", Reason: "stale-base", Detail: "base moved"})

	passStep(t, l)
	passStep(t, l)

	if got, ok := faultOf(t, f, "item-consumer"); !ok || got.Reason != "stale-base" || got.ClearKind == "item" {
		t.Fatalf("consumer fault = %+v (%v), want visible and unlinked", got, ok)
	}
	if got := investigationCount(t, f, "drain-hold:"); got != 0 {
		t.Fatalf("consumer drain-hold investigations = %d, want 0", got)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var edges, alerts int
		if err := r.QueryRow(`SELECT count(*) FROM item_edges WHERE item_id='item-consumer' AND kind='blocked_by'`).Scan(&edges); err != nil {
			return err
		}
		if edges != 0 {
			t.Fatalf("consumer blocked_by edges = %d, want 0", edges)
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE kind=? AND object_type='invariant' AND object_id LIKE 'consumer-item-fault:%'`, invariants.AlertKind).Scan(&alerts); err != nil {
			return err
		}
		if alerts != 1 {
			t.Fatalf("consumer fault escalation alerts = %d, want 1", alerts)
		}
		var raw []byte
		if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='invariant' AND object_id LIKE 'consumer-item-fault:%'`, invariants.AlertKind).Scan(&raw); err != nil {
			return err
		}
		var alert invariants.AlertPayload
		if err := json.Unmarshal(raw, &alert); err != nil {
			return err
		}
		if alert.Subject != "item-consumer" || !strings.Contains(alert.Observed, "stale-base") {
			t.Fatalf("consumer fault escalation = %+v, want the original fault", alert)
		}
		return nil
	})
}

// TestTillrSourceRepoFaultAdmissionStillFiles confirms the source-repo D-OD8 exception.
func TestTillrSourceRepoFaultAdmissionStillFiles(t *testing.T) {
	f, l := passFixture(t, "item-source")
	module := filepath.Join(f.root, "tools", "tillr", "go.mod")
	if err := os.MkdirAll(filepath.Dir(module), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(module, []byte("module github.com/mschulkind-oss/tillr\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-source", RunID: "run-source", LaneID: "lane-1", Reason: "stale-base", Detail: "base moved"})
	passStep(t, l)
	assertAdmittedTo(t, f, "item-source", "stale-base")
}

// TestPassAdmitsEveryFaultReason raises each named reason unlinked and shows the per-pass step
// admits it to an open investigation with a drain-moved hold and one blocked_by edge.
func TestPassAdmitsEveryFaultReason(t *testing.T) {
	for _, reason := range passAdmissionReasons {
		t.Run(reason, func(t *testing.T) {
			f, l := passFixture(t, "item-a")
			admissionLoop(t, f, l)
			raiseUnlinked(t, f, l, ItemFault{ItemID: "item-a", RunID: "run-a", LaneID: "lane-1", Reason: reason, Detail: "boom"})
			passStep(t, l)
			assertAdmittedTo(t, f, "item-a", reason)
		})
	}
}

// TestPassAdmitsExecSetupRefusal covers the exec setup refusal the drain holds as settle-failed.
func TestPassAdmitsExecSetupRefusal(t *testing.T) {
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	detail := "run: exec could not run run-a: exit status 2: tillr-run: usage"
	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-a", RunID: "run-a", LaneID: "lane-1", Reason: ReasonSettleFailed, Detail: detail})
	passStep(t, l)
	assertAdmittedTo(t, f, "item-a", ReasonSettleFailed)
}

// TestPassAdmitsVerifyTriageRepeatAndLinksIt: a repeated verify-triage that was held unlinked is
// linked by the next raise, rather than being left open and unlinked.
func TestPassAdmitsVerifyTriageRepeatAndLinksIt(t *testing.T) {
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	fault := ItemFault{ItemID: "item-a", RunID: "run-a", LaneID: "lane-1", Reason: "verify-triage", Detail: "verifier repeat"}
	raiseUnlinked(t, f, l, fault)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, fault)
		return err
	})
	assertAdmittedTo(t, f, "item-a", "verify-triage")
}

// TestPassSkipsFinishedItemWithoutStoppingOthers: an unlinked fault on a finished item is skipped,
// the pass succeeds, and another item's fault is still admitted in the same pass.
func TestPassSkipsFinishedItemWithoutStoppingOthers(t *testing.T) {
	f, l := passFixture(t, "item-done", "item-live")
	admissionLoop(t, f, l)
	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-done", RunID: "run-done", LaneID: "lane-1", Reason: "stage-failed", Detail: "boom"})
	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-live", RunID: "run-live", LaneID: "lane-1", Reason: "stage-failed", Detail: "boom"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-done'`)
		return err
	})
	passStep(t, l)
	assertAdmittedTo(t, f, "item-live", "stage-failed")
	if got, ok := faultOf(t, f, "item-done"); !ok || got.ClearKind == "item" {
		t.Fatalf("finished item fault = %+v (%v), want still held and unlinked", got, ok)
	}
}

// TestPassAdmitsHostBoundaryViolationFromBoundaryCheck: a host-boundary-violation is folded from a
// dirty boundary.check and never passes a write, so only the per-pass step can admit it.
func TestPassAdmitsHostBoundaryViolationFromBoundaryCheck(t *testing.T) {
	f, l := passFixture(t, "item-b")
	admissionLoop(t, f, l)
	refs := []runRef{{RunID: "run-b", ItemID: "item-b", LaneID: "lane-1"}}
	violations := []Violation{{Kind: "path", Detail: "wrote outside the lane"}}
	if err := l.recordBoundaryCheck(context.Background(), BoundaryScopeRun, "tick", refs, []string{l.lanePath("lane-1")}, violations, l.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	if got, ok := faultOf(t, f, "item-b"); !ok || got.Reason != "host-boundary-violation" || got.ClearKind == "item" {
		t.Fatalf("folded boundary fault = %+v (%v), want unlinked host-boundary-violation", got, ok)
	}
	passStep(t, l)
	assertAdmittedTo(t, f, "item-b", "host-boundary-violation")
}

// TestPreexistingItemFaultIsAdmittedOncePerHoldGeneration checks that retrying a pass does not
// create a second investigation or change the investigation assigned to the active hold.
func TestPreexistingItemFaultIsAdmittedOncePerHoldGeneration(t *testing.T) {
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-a", RunID: "run-a", LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "pre-existing hold"})

	passStep(t, l)
	first := investigationOf(t, f, "item-a")
	passStep(t, l)
	if got := investigationOf(t, f, "item-a"); got != first {
		t.Fatalf("investigation changed on repeated pass: first %s, then %s", first, got)
	}
	if got := investigationCount(t, f, "drain-hold:"+ReasonStageFailed); got != 1 {
		t.Fatalf("investigations for hold generation = %d, want 1", got)
	}
}

// TestUnreadableInfrastructureFailureDoesNotBlockLaterAdmission keeps one malformed record from
// aborting the sweep before a later valid item-fault hold is admitted.
func TestUnreadableInfrastructureFailureDoesNotBlockLaterAdmission(t *testing.T) {
	f, l := passFixture(t, "item-a", "item-b")
	admissionLoop(t, f, l)
	var report bytes.Buffer
	l.cfg.Report = &report

	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-a", RunID: "run-broken", LaneID: "lane-1", Reason: ReasonInfrastructureRepeat, Detail: "repeated infrastructure failure"})
	raiseUnlinked(t, f, l, ItemFault{ItemID: "item-b", RunID: "run-b", LaneID: "lane-1", Reason: ReasonStageFailed, Detail: "stage failed"})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events (ts, kind, object_type, object_id, payload) VALUES (?, ?, 'item', ?, ?)`,
			l.cfg.Now().UnixMilli(), infrastructureFailureKind, "item-a", `{"run_id":"run-broken","backend":false}`)
		return err
	})

	passStep(t, l)
	if got, ok := faultOf(t, f, "item-a"); !ok || got.ClearKind == "item" {
		t.Fatalf("unreadable infrastructure fault was admitted: %+v (%v)", got, ok)
	}
	assertAdmittedTo(t, f, "item-b", ReasonStageFailed)
	if !strings.Contains(report.String(), "unreadable infrastructure-failure record") {
		t.Fatalf("report %q does not identify skipped infrastructure record", report.String())
	}
}

// TestInfrastructureRepeatWaitsForClosedBackend: the repeat is not admitted at raise, is not
// admitted while its backend reads closed, is admitted once the backend reads open, and a later
// qualifying recovery clears it with its edge and hold removed.
func TestInfrastructureRepeatWaitsForClosedBackend(t *testing.T) {
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	ctx := context.Background()
	d := Decision{ItemID: "item-a", LaneID: "lane-1", Seat: "build", RunRequest: &run.Request{}}
	adapterFault := run.Record{RunID: "run-adapter-admit", ItemID: d.ItemID, LaneID: d.LaneID, Backend: "fixture", Route: "model",
		State: run.StateExited, ExitCode: code(1), EndCause: run.EndAdapterFault, AdapterFault: "adapter rejected the call"}
	if held, err := l.recordInfrastructureFailure(ctx, d, adapterFault, ""); err != nil || !held {
		t.Fatalf("adapter fault = (%v, %v), want held", held, err)
	}
	if got, _ := faultOf(t, f, d.ItemID); got.Reason != ReasonInfrastructureRepeat || got.ClearKind == "item" {
		t.Fatalf("repeat admitted at raise: %+v", got)
	}

	// The backend closes: the repeat waits for its probe.
	backendRun(t, f, "broken-admit", "fixture", 2)
	passStep(t, l)
	if got, _ := faultOf(t, f, d.ItemID); got.ClearKind == "item" {
		t.Fatalf("repeat admitted while its backend reads closed: %+v", got)
	}

	// The backend reopens on a passing probe with no qualifying recovery: the next pass admits it.
	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatalf("probe: %v", err)
	}
	passStep(t, l)
	inv := assertAdmittedTo(t, f, d.ItemID, ReasonInfrastructureRepeat)

	// A later qualifying recovery clears the admitted repeat, its edge and its hold.
	appendBackendProbe(t, f, "fixture", policyProbe("digest-after-admission"))
	if err := l.releaseRecoveredInfrastructureRepeatFaults(ctx); err != nil {
		t.Fatal(err)
	}
	assertInfrastructureRepeatHeld(t, f, d.ItemID, false)
	if n := edgeCount(t, f, d.ItemID, inv); n != 0 {
		t.Fatalf("blocked_by edge to %s remains after the recovery clear: %d", inv, n)
	}
	if movers := holdMoverFor(t, f, d.ItemID); len(movers) != 0 {
		t.Fatalf("active holds %v remain after the recovery clear", movers)
	}
}

// TestInfrastructureRepeatWithoutRecordedBackendIsAdmitted: no probe can clear a repeat with no
// recorded backend, so the next pass admits it.
func TestInfrastructureRepeatWithoutRecordedBackendIsAdmitted(t *testing.T) {
	f, l := passFixture(t, "item-n")
	admissionLoop(t, f, l)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-n", RunID: "run-n", LaneID: "lane-1", Reason: ReasonInfrastructureRepeat, Detail: "identical infrastructure endings"})
		return err
	})
	if got, _ := faultOf(t, f, "item-n"); got.ClearKind == "item" {
		t.Fatalf("repeat admitted at raise: %+v", got)
	}
	passStep(t, l)
	assertAdmittedTo(t, f, "item-n", ReasonInfrastructureRepeat)
}

// TestClearedCandidateMismatchFilesNoInvestigationForSameRun: a mismatch cleared for a run and
// raised again for that run files no investigation while the cleared investigation is open.
func TestClearedCandidateMismatchFilesNoInvestigationForSameRun(t *testing.T) {
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	mismatch := ItemFault{ItemID: "item-a", RunID: "run-m", LaneID: "lane-1", HeadSHA: "abc1234", Reason: "candidate-record-mismatch", Detail: "head moved"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, mismatch)
		return err
	})
	active, ok := faultOf(t, f, "item-a")
	if !ok || active.ClearItem == "" {
		t.Fatalf("first mismatch = %+v (%v), want admitted", active, ok)
	}
	before := investigationCount(t, f, "drain-hold:candidate-record-mismatch")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := ClearItemFaultHold(tx, "item-a", active.Seq, l.cfg.Now())
		return err
	})
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, mismatch)
		return err
	})
	if _, ok := faultOf(t, f, "item-a"); ok {
		t.Fatal("cleared mismatch was derived again for the same run")
	}
	if after := investigationCount(t, f, "drain-hold:candidate-record-mismatch"); after != before {
		t.Fatalf("investigations filed for a cleared same-run mismatch: %d -> %d", before, after)
	}
}

// TestAcquittingAdmittedFaultRemovesEdgeAndHold: acquittal clears an admitted fault's hold and
// blocked_by edge; the investigation itself stays open.
func TestAcquittingAdmittedFaultRemovesEdgeAndHold(t *testing.T) {
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, ItemFault{ItemID: "item-a", RunID: "run-a", LaneID: "lane-1", Reason: "stage-failed", Detail: "boom"})
		return err
	})
	inv := investigationOf(t, f, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error { return AcquitRun(tx, "run-a", "operator checked attribution", l.cfg.Now()) })
	if itemFaultActive(t, f, "item-a") {
		t.Fatal("acquitted fault stays active")
	}
	if movers := holdMoverFor(t, f, "item-a"); len(movers) != 0 {
		t.Fatalf("active holds %v remain after acquittal", movers)
	}
	if n := edgeCount(t, f, "item-a", inv); n != 0 {
		t.Fatalf("blocked_by edge to %s remains after acquittal: %d", inv, n)
	}
	if !investigationOpen(t, f, inv) {
		t.Fatalf("acquittal finished investigation %s", inv)
	}
}

// TestSettledMismatchMayBeRaisedAgainAndCitesIt: after its investigation settles, a mismatch for
// the same run is derived again and files a new investigation citing the settled one.
func TestSettledMismatchMayBeRaisedAgainAndCitesIt(t *testing.T) {
	f, l := passFixture(t, "item-a")
	admissionLoop(t, f, l)
	mismatch := ItemFault{ItemID: "item-a", RunID: "run-m", LaneID: "lane-1", HeadSHA: "abc1234", Reason: "candidate-record-mismatch", Detail: "head moved"}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, mismatch)
		return err
	})
	first := investigationOf(t, f, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, first)
		return err
	})
	if err := l.clearLandedItemFaults(context.Background()); err != nil {
		t.Fatal(err)
	}
	if itemFaultActive(t, f, "item-a") {
		t.Fatal("settled investigation left the mismatch active")
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := l.appendItemFaultTx(tx, mismatch)
		return err
	})
	second := investigationOf(t, f, "item-a")
	if second == first {
		t.Fatalf("re-raised mismatch joined the settled investigation %s", first)
	}
	var words string
	fixtureRead(t, f, func(r *store.Reader) error {
		return r.QueryRow(`SELECT words FROM request_words WHERE item_id=?`, second).Scan(&words)
	})
	if !strings.Contains(words, first) {
		t.Fatalf("re-raised investigation words do not cite %s: %q", first, words)
	}
}
