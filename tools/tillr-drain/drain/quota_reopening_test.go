package drain

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSuccessfulBackendProbeReopensQuotaWindow(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	reset := at.Add(time.Hour).Truncate(time.Second)
	report := filepath.Join(f.root, "quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix()))
	refuse := func(runID, backend string) {
		t.Helper()
		rec := run.Record{RunID: runID, ItemID: "item-b", LaneID: "lane-1", Backend: backend, State: run.StateExited,
			ExitCode: code(1), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}}
		fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		if err := l.recordBackendWindow(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	probe := func(backend, command string) error {
		return ProbeBackend(ctx, f.storePath, f.root, backend, []string{command})
	}
	success := func(backend string) {
		t.Helper()
		if err := probe(backend, "/bin/true"); err != nil {
			t.Fatal(err)
		}
	}
	held := func() {
		t.Helper()
		if d := mustPlan(t, l)[0].decision; d.Action != ActionHold || d.Reason != ReasonBackendWindow {
			t.Fatalf("expected quota hold, got %+v", d)
		}
	}

	success("fixture") // An older success cannot clear a later refusal.
	refuse("refused", "fixture")
	refuse("other-refused", "other")
	success("unrelated")
	held()
	if err := probe("fixture", "/bin/false"); err == nil {
		t.Fatal("failed probe returned success")
	}
	held()
	success("fixture")
	if d := mustPlan(t, l)[0].decision; d.Action != ActionDispatch || d.RunRequest.Backend != "fixture" {
		t.Fatalf("expected dispatch to reopened backend, got %+v", d)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM backend_windows WHERE backend='fixture' AND closure_state='closed'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("reopened backend still has a closed window: count=%d err=%v", n, err)
		}
		if err := r.QueryRow(`SELECT count(*) FROM backend_windows WHERE backend='other' AND closure_state='closed'`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("unrelated window changed: count=%d err=%v", n, err)
		}
		if err := r.QueryRow(`SELECT count(*) FROM events e JOIN events p ON p.seq=json_extract(e.payload,'$.probe_seq')
			JOIN events f ON f.object_id=json_extract(e.payload,'$.run_id') AND f.kind=?
			WHERE e.kind='drain.backend-quota-reopened' AND e.object_id='fixture'
			AND p.kind=? AND p.object_id=e.object_id AND json_extract(p.payload,'$.success')=1
			AND f.object_id='refused' AND f.seq<p.seq AND p.seq<e.seq`, run.FinishKind, backendProbeKind).Scan(&n); err != nil || n != 1 {
			t.Fatalf("reopening did not name its successful probe and refusal: count=%d err=%v", n, err)
		}
		return nil
	})

	refuse("refused-again", "fixture")
	held()
	success("fixture")
	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" || result.Dispatched != 1 {
		t.Fatalf("next pass did not dispatch held work: stop=%q err=%v result=%+v", stop, err, result)
	}
	c, ok := l.waitCompletion(hangGuard)
	if !ok {
		t.Fatal("dispatched run did not finish")
	}
	if c.itemID != "item-a" || c.outcome.err != nil {
		t.Fatalf("unexpected run completion: item=%s err=%v", c.itemID, c.outcome.err)
	}
}

// Collect async inline starts without waiting for the workers held by the fixture.
func collectReopenProbeStarts(t *testing.T, l *Loop, result *LoopResult, count int) {
	t.Helper()
	for i := 0; i < count; i++ {
		c, ok := l.waitCompletion(hangGuard)
		if !ok || c.step != "start" {
			t.Fatalf("expected start completion %d/%d, got ok=%v step=%q item=%q", i+1, count, ok, c.step, c.itemID)
		}
		if stop, err := l.takeCompletion(c, result); stop != "" || err != nil {
			t.Fatalf("start completion %d/%d: stop=%q err=%v", i+1, count, stop, err)
		}
	}
}

func TestReopenRampUpGatesToOneProbeAndReleasesOnCleanExit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	steps := &triggerSteps{started: make(chan string, 6), requests: make(chan run.Request, 6), release: make(chan struct{}), store: f.storePath}
	l.cfg.Steps = steps
	released := false
	defer func() {
		if !released {
			close(steps.release)
		}
		drainOwned(t, l, &LoopResult{})
	}()

	reset := at.Add(time.Hour).Truncate(time.Second)
	report := filepath.Join(f.root, "quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix()))
	rec := run.Record{RunID: "refused-ramp", ItemID: "item-x", LaneID: "lane-1", Backend: "fixture", State: run.StateExited,
		ExitCode: code(1), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.recordBackendWindow(ctx, rec); err != nil {
		t.Fatal(err)
	}
	for _, p := range mustPlan(t, l) {
		if p.decision.Action != ActionHold || p.decision.Reason != ReasonBackendWindow {
			t.Fatalf("expected quota hold while closed, got %+v", p.decision)
		}
	}

	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}

	// Reopened: first pass must admit at most 1 probe run and hold the rest.
	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("reopen pass failed: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != 1 {
		t.Fatalf("expected exactly 1 probe run dispatched on reopen, got %d", result.Dispatched)
	}
	select {
	case <-steps.started:
	case <-time.After(hangGuard):
		t.Fatal("probe run did not start")
	}

	// While probe is running before cool-in, remaining items stay gated.
	at = at.Add(10 * time.Second)
	heldByProbe := 0
	for _, p := range mustPlan(t, l) {
		if p.decision.Action == ActionHold && p.decision.Reason == ReasonAgentLimit && p.decision.DeferredBy == "reopen-probe:fixture" {
			heldByProbe++
		}
	}
	if heldByProbe != 2 {
		t.Fatalf("expected 2 items held by reopen-probe gate, got %d", heldByProbe)
	}

	// Clean exit of the probe releases full capacity immediately.
	close(steps.release)
	released = true
	c, ok := l.waitCompletion(hangGuard)
	if !ok {
		t.Fatal("probe run did not finish")
	}
	if stop, err := l.takeCompletion(c, &result); err != nil || stop != "" {
		t.Fatalf("takeCompletion: stop=%q err=%v", stop, err)
	}

	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("post-probe pass failed: stop=%q err=%v", stop, err)
	}
	collectReopenProbeStarts(t, l, &result, 2)
	if result.Dispatched != 3 {
		t.Fatalf("expected remaining items dispatched after clean probe exit (total 3: probe + item-b + item-c), got %d", result.Dispatched)
	}
}

func TestReopenRampUpReleasesOn60sCoolInWhileProbeHealthy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, l := passFixture(t, "item-a", "item-b", "item-c")
	l.cfg.Lanes = []string{"lane-1", "lane-2", "lane-3"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	steps := &triggerSteps{started: make(chan string, 3), requests: make(chan run.Request, 3), release: make(chan struct{}), store: f.storePath}
	l.cfg.Steps = steps
	defer func() {
		close(steps.release)
		drainOwned(t, l, &LoopResult{})
	}()

	// Close backend via infrastructure failure.
	rec := run.Record{RunID: "infra-fail", ItemID: "item-x", LaneID: "lane-1", Backend: "fixture", State: run.StateExited,
		ExitCode: code(1), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339)}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := RecordBackendOutcomes(ctx, f.storePath); err != nil {
		t.Fatal(err)
	}
	for _, p := range mustPlan(t, l) {
		if p.decision.Action != ActionHold || p.decision.Reason != ReasonBackendClosed {
			t.Fatalf("expected backend-closed hold, got %+v", p.decision)
		}
	}

	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}

	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("reopen pass failed: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != 1 {
		t.Fatalf("expected exactly 1 probe run dispatched on reopen, got %d", result.Dispatched)
	}
	select {
	case <-steps.started:
	case <-time.After(hangGuard):
		t.Fatal("probe run did not start")
	}

	wantExpiry := at.Add(60 * time.Second)
	if gotExpiry := l.scale.reopenRamp.NextCoolInExpiry(); !gotExpiry.Equal(wantExpiry) {
		t.Fatalf("NextCoolInExpiry = %v, want %v", gotExpiry, wantExpiry)
	}

	// At +59s, still gated.
	at = at.Add(59 * time.Second)
	heldByProbe := 0
	for _, p := range mustPlan(t, l) {
		if p.decision.Action == ActionHold && p.decision.Reason == ReasonAgentLimit && p.decision.DeferredBy == "reopen-probe:fixture" {
			heldByProbe++
		}
	}
	if heldByProbe != 2 {
		t.Fatalf("expected 2 items held at +59s before cool-in, got %d", heldByProbe)
	}

	// At +60s while probe is still running and healthy, remaining capacity opens.
	at = at.Add(1 * time.Second)
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("cool-in pass failed: stop=%q err=%v", stop, err)
	}
	collectReopenProbeStarts(t, l, &result, 2)
	if result.Dispatched != 3 {
		t.Fatalf("expected remaining 2 items dispatched after 60s cool-in (total 3), got %d", result.Dispatched)
	}
}

func TestReopenRampUpCompletionHandoffRespectsInFlightProbe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Policy.Seats = map[string]string{"build": "fixture"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	l.cfg.DisableFilingRead = true
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/two-step@v1.json"), `{"name":"two-step","version":1,"stages":[{"id":"first","kind":"agent","seat":"build","access":"read_only"},{"id":"second","kind":"agent","seat":"build","access":"write"}],"edges":[{"from_node":"first","to_node":"second"}]}`+"\n")
	runGit(t, f.root, "add", "config/tillr/workflows/two-step@v1.json")
	runGit(t, f.root, "commit", "-qm", "add two-step workflow")
	// The fake stager does not move checkouts when the workflow commit advances
	// trunk. Match the dispatch base before exercising the completion handoff.
	for _, lane := range l.cfg.Lanes {
		if err := l.resetLane(ctx, lane); err != nil {
			t.Fatal(err)
		}
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='two-step@v1', seat='build' WHERE item_id='item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-b'`, StateBlocked)
		return err
	})
	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	// A pass that finds nothing to dispatch waits for a trigger; the fixed clock must move on.
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		at = at.Add(l.fallbackReplanInterval())
		ch := make(chan time.Time, 1)
		ch <- at
		return ch, func() {}
	}

	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	steps := &selectiveReleaseSteps{
		recordingSteps: &recordingSteps{},
		started:        make(chan string, 4),
		releaseByItem: map[string]chan struct{}{
			"item-a": releaseA,
			"item-b": releaseB,
		},
		store: f.storePath,
	}
	l.cfg.Steps = steps
	closedA, closedB := false, false
	defer func() {
		if !closedA {
			close(releaseA)
		}
		if !closedB {
			close(releaseB)
		}
		drainOwned(t, l, &LoopResult{})
	}()

	// Dispatch item-a on stage 0 before closure.
	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" || result.Dispatched != 1 {
		t.Fatalf("initial pass: stop=%q err=%v dispatched=%d plans=%+v", stop, err, result.Dispatched, mustPlan(t, l))
	}
	select {
	case <-steps.started:
	case <-time.After(hangGuard):
		t.Fatal("item-a did not start")
	}

	// Close fixture and then reopen it while item-a stage 0 is still running.
	reset := at.Add(time.Hour).Truncate(time.Second)
	report := filepath.Join(f.root, "quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix()))
	rec := run.Record{RunID: "refused-handoff", ItemID: "item-x", LaneID: "lane-2", Backend: "fixture", State: run.StateExited,
		ExitCode: code(1), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.recordBackendWindow(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("closed pass: stop=%q err=%v", stop, err)
	}
	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}

	// Unblock item-b and dispatch it as the single probe run on the reopened backend.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = 'item-b'`, "in-queue")
		return err
	})
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" || result.Dispatched != 2 {
		t.Fatalf("reopen probe pass: stop=%q err=%v dispatched=%d", stop, err, result.Dispatched)
	}
	select {
	case <-steps.started:
	case <-time.After(hangGuard):
		t.Fatal("item-b probe did not start")
	}

	// Finish item-a stage 0: completion handoff must NOT dispatch stage 1 onto
	// the reopened backend while item-b's probe is still in flight.
	close(releaseA)
	closedA = true
	c, ok := l.waitCompletion(hangGuard)
	if !ok || c.itemID != "item-a" {
		t.Fatalf("expected item-a completion, got ok=%t item=%q", ok, c.itemID)
	}
	if stop, err := l.takeCompletion(c, &result); err != nil || stop != "" {
		t.Fatalf("takeCompletion: stop=%q err=%v", stop, err)
	}
	// Settle item-a stage 0 so completion handoff attempts to dispatch stage 1.
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("settle pass: stop=%q err=%v", stop, err)
	}
	cSettle, ok := l.waitCompletion(hangGuard)
	if !ok || cSettle.itemID != "item-a" {
		t.Fatalf("expected item-a settle completion, got ok=%t item=%q", ok, cSettle.itemID)
	}
	if stop, err := l.takeCompletion(cSettle, &result); err != nil || stop != "" {
		t.Fatalf("takeCompletion settle: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != 2 {
		t.Fatalf("completion handoff dispatched a second concurrent run on reopened backend: dispatched=%d", result.Dispatched)
	}

	heldA := false
	plans := mustPlan(t, l)
	for _, p := range plans {
		if p.decision.ItemID == "item-a" && p.decision.Action == ActionHold && p.decision.Reason == ReasonAgentLimit && p.decision.DeferredBy == "reopen-probe:fixture" {
			heldA = true
		}
	}
	if !heldA {
		t.Fatalf("expected item-a next node to be held by reopen-probe:fixture, got %+v", plans)
	}
}

func TestReopenRampUpCoordinatedStageFailureCancelsProbeReservation(t *testing.T) {
	ctx := context.Background()
	_, l := passFixture(t, "item-a")
	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }

	l.scale.reopenRamp.ObserveShut(map[string]bool{"fixture": true}, at)
	l.scale.reopenRamp.ObserveShut(map[string]bool{}, at.Add(time.Second))

	// Simulate applyReadyPlan reserving the probe for the stage coordinator.
	l.scale.reopenRamp.ReserveProbe("fixture", "run-stage-fail")
	if snap := l.scale.reopenRamp.Snapshot(); snap["fixture"] != 0 {
		t.Fatalf("expected reserved probe slot 0, got %v", snap)
	}

	// Force runCoordinatedStage to fail by clearing LaneRoot.
	savedLaneRoot := l.cfg.LaneRoot
	l.cfg.LaneRoot = ""
	work := &pendingWork{
		Decision: Decision{
			ItemID: "item-a",
			LaneID: "lane-1",
			RunRequest: &run.Request{
				RunID:   "run-stage-fail",
				ItemID:  "item-a",
				Backend: "fixture",
			},
		},
	}
	l.stageLaunch.StageWG.Add(1)
	l.runCoordinatedStage(ctx, "item-a", "run-stage-fail", work, &LoopResult{})
	l.cfg.LaneRoot = savedLaneRoot
	// Drain the reported stage error completion so drainOwned isn't needed.
	_, _ = l.waitCompletion(hangGuard)

	if snap := l.scale.reopenRamp.Snapshot(); snap["fixture"] != 1 {
		t.Fatalf("expected CancelProbe on coordinated stage failure to restore 1 probe slot, got %v", snap)
	}
	if !l.scale.reopenRamp.NextCoolInExpiry().IsZero() {
		t.Fatalf("expected zero NextCoolInExpiry after cancelled stage, got %v", l.scale.reopenRamp.NextCoolInExpiry())
	}

	// Advancing >60s must NOT release full capacity when no probe actually ran.
	at = at.Add(2 * time.Minute)
	l.scale.reopenRamp.ObserveShut(map[string]bool{}, at)
	if snap := l.scale.reopenRamp.Snapshot(); snap["fixture"] != 1 {
		t.Fatalf("expected backend to remain 1-probe gated after failed stage + 2m, got %v", snap)
	}
}

func TestReopenRampUpParallelNodesRespectProbeLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Policy.Seats = map[string]string{
		"open-seat":   "open-backend",
		"reopen-seat": "fixture",
	}
	l.cfg.Policy.Backends["open-backend"] = Backend{Adapter: "/bin/true"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	l.cfg.DisableFilingRead = true
	if err := os.MkdirAll(filepath.Join(f.root, "config/tillr/workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	// Parallel stage with node 0 on open-seat and node 1 on reopen-seat (fixture).
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/parallel-reopen@v1.json"), `{"name":"parallel-reopen","version":1,"stages":[{"id":"r1","kind":"agent","seat":"open-seat","access":"read_only"},{"id":"r2","kind":"agent","seat":"reopen-seat","access":"read_only"},{"id":"build","kind":"agent","seat":"open-seat","access":"write"}],"edges":[{"from_node":"r1","to_node":"build"},{"from_node":"r2","to_node":"build"}]}`+"\n")
	// Parallel stage with two nodes both targeting reopen-seat (fixture).
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/parallel-double@v1.json"), `{"name":"parallel-double","version":1,"stages":[{"id":"r1","kind":"agent","seat":"reopen-seat","access":"read_only"},{"id":"r2","kind":"agent","seat":"reopen-seat","access":"read_only"},{"id":"build","kind":"agent","seat":"open-seat","access":"write"}],"edges":[{"from_node":"r1","to_node":"build"},{"from_node":"r2","to_node":"build"}]}`+"\n")
	runGit(t, f.root, "add", "config/tillr/workflows/parallel-reopen@v1.json", "config/tillr/workflows/parallel-double@v1.json")
	runGit(t, f.root, "commit", "-qm", "add parallel reopen workflows")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET workflow='parallel-double@v1', seat='reopen-seat' WHERE item_id='item-a'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET workflow='parallel-reopen@v1', seat='open-seat' WHERE item_id='item-b'`)
		return err
	})

	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	steps := &selectiveReleaseSteps{
		recordingSteps: &recordingSteps{},
		started:        make(chan string, 6),
		releaseByItem: map[string]chan struct{}{
			"item-a": releaseA,
			"item-b": releaseB,
		},
		store: f.storePath,
	}
	l.cfg.Steps = steps
	closedA, closedB := false, false
	defer func() {
		if !closedA {
			close(releaseA)
		}
		if !closedB {
			close(releaseB)
		}
		drainOwned(t, l, &LoopResult{})
	}()

	baseSHA := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))
	for _, lane := range l.cfg.Lanes {
		if err := os.MkdirAll(l.laneDirPath(lane), 0755); err != nil {
			t.Fatal(err)
		}
		// Lane metadata that the primary stager writes; parallel siblings copy it
		// when they stage, so a missing file holds the sibling before dispatch.
		laneDir := l.laneDirPath(lane)
		writeForkFile(t, filepath.Join(laneDir, "brief.md"), "# brief\n")
		writeForkFile(t, filepath.Join(laneDir, SessionIDFile), "33b5f2d2-0cd4-4a49-b293-c58f5635561f\n")
		writeForkFile(t, filepath.Join(laneDir, endingCapabilityFile), "footer\n")
		writeForkFile(t, filepath.Join(laneDir, FenceFile), "briefs/\n")
		writeForkFile(t, filepath.Join(laneDir, BaseSHAFile), baseSHA+"\n")
	}
	// Reopen fixture (1 probe slot available).
	l.scale.reopenRamp.ObserveShut(map[string]bool{"fixture": true}, at)
	l.scale.reopenRamp.ObserveShut(map[string]bool{}, at.Add(time.Second))
	at = at.Add(time.Second)

	// Pass 1: item-a has 2 parallel nodes both on fixture (1 probe slot) -> must NOT launch 2 concurrent runs!
	// item-b has 1 node on open-backend and 1 node on fixture (1 probe slot) -> item-b launches (using the 1 probe slot on fixture).
	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("pass 1 failed: stop=%q err=%v", stop, err)
	}
	collectReopenProbeStarts(t, l, &result, 1)
	if result.Dispatched != 1 {
		t.Fatalf("expected only item-b (1 probe on fixture) to dispatch, got dispatched=%d", result.Dispatched)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-steps.started:
		case <-time.After(hangGuard):
			t.Fatalf("expected item-b parallel node %d to start", i)
		}
	}

	// While item-b's probe on fixture is in flight, reserve/pass again must NOT launch item-a.
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("pass 2 failed: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != 1 {
		t.Fatalf("expected item-a still blocked while probe in flight, got dispatched=%d", result.Dispatched)
	}

	// Finish item-b cleanly: releases fixture capacity so item-a can now launch both parallel nodes.
	close(releaseB)
	closedB = true
	c, ok := l.waitCompletion(hangGuard)
	if !ok || c.itemID != "item-b" {
		t.Fatalf("expected item-b completion, got ok=%t item=%q", ok, c.itemID)
	}
	if stop, err := l.takeCompletion(c, &result); err != nil || stop != "" {
		t.Fatalf("takeCompletion: stop=%q err=%v", stop, err)
	}
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("post-probe pass failed: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != 2 {
		t.Fatalf("expected item-a to dispatch after clean probe exit, got dispatched=%d", result.Dispatched)
	}
}

func TestReopenRampUpSharedSeatSelectionRespectsProbeLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Policy.Seats = map[string]string{"build": "primary-b"}
	l.cfg.Policy.SeatLists = map[string][]string{"build": {"primary-b", "reopened-b"}}
	l.cfg.Policy.SeatShares = map[string][]float64{"build": {0.5, 0.5}}
	l.cfg.Policy.Backends["primary-b"] = Backend{Adapter: "/bin/true"}
	l.cfg.Policy.Backends["reopened-b"] = Backend{Adapter: "/bin/true"}

	// Seed seat_dispatches so primary-b already has 2 dispatches and reopened-b has 0,
	// forcing ChooseSeatBackend (proportional shares) to pick reopened-b for both items.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, id := range []string{"prior-1", "prior-2"} {
			if _, err := tx.Exec(`INSERT INTO seat_dispatches(run_id, seat, backend) VALUES(?, 'build', 'primary-b')`, id); err != nil {
				return err
			}
		}
		return nil
	})

	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	steps := &selectiveReleaseSteps{
		recordingSteps: &recordingSteps{},
		started:        make(chan string, 4),
		releaseByItem: map[string]chan struct{}{
			"item-a": releaseA,
			"item-b": releaseB,
		},
		store: f.storePath,
	}
	l.cfg.Steps = steps
	closedA, closedB := false, false
	defer func() {
		if !closedA {
			close(releaseA)
		}
		if !closedB {
			close(releaseB)
		}
		drainOwned(t, l, &LoopResult{})
	}()

	// Reopen reopened-b (1 probe slot available).
	l.scale.reopenRamp.ObserveShut(map[string]bool{"reopened-b": true}, at)
	l.scale.reopenRamp.ObserveShut(map[string]bool{}, at.Add(time.Second))
	at = at.Add(time.Second)

	// Pass 1: ChooseSeatBackend picks reopened-b for item-a (1st probe) and must NOT
	// also dispatch item-b onto reopened-b while item-a's probe is in flight.
	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("reopen pass failed: stop=%q err=%v", stop, err)
	}
	collectReopenProbeStarts(t, l, &result, 1)
	if result.Dispatched != 1 {
		t.Fatalf("expected only 1 probe run dispatched on reopened-b via shared seat, got %d", result.Dispatched)
	}
	select {
	case <-steps.started:
	case <-time.After(hangGuard):
		t.Fatal("item-a probe did not start")
	}

	// Pass 2 while probe is still running: item-b must still NOT dispatch onto reopened-b.
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("second pass failed: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != 1 {
		t.Fatalf("expected item-b held while reopened-b probe in flight, got dispatched=%d", result.Dispatched)
	}

	// Clean exit of item-a's probe releases full capacity so item-b can dispatch onto reopened-b.
	close(releaseA)
	closedA = true
	c, ok := l.waitCompletion(hangGuard)
	if !ok || c.itemID != "item-a" {
		t.Fatalf("expected item-a completion, got ok=%t item=%q", ok, c.itemID)
	}
	if stop, err := l.takeCompletion(c, &result); err != nil || stop != "" {
		t.Fatalf("takeCompletion: stop=%q err=%v", stop, err)
	}
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("post-probe pass failed: stop=%q err=%v", stop, err)
	}
	collectReopenProbeStarts(t, l, &result, 2)
	if result.Dispatched != 3 {
		t.Fatalf("expected item-a next node and item-b to dispatch after clean probe exit (total 3), got dispatched=%d", result.Dispatched)
	}
}

type selectiveReleaseSteps struct {
	*recordingSteps
	started       chan string
	releaseByItem map[string]chan struct{}
	store         string
}

func (s *selectiveReleaseSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.started <- req.RunID
	if ch := s.releaseByItem[req.ItemID]; ch != nil {
		select {
		case <-ch:
		case <-ctx.Done():
			return run.Record{}, "", ctx.Err()
		}
	}
	code0 := 0
	rec := run.Record{
		RunID:      req.RunID,
		ItemID:     req.ItemID,
		LaneID:     req.LaneID,
		Backend:    req.Backend,
		State:      run.StateExited,
		ExitCode:   &code0,
		StartedAt:  time.Now().UTC().Format(time.RFC3339),
		FinishedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if s.store != "" {
		st, err := store.Open(ctx, s.store, true)
		if err != nil {
			return run.Record{}, "", err
		}
		defer st.Close()
		if err := st.WriteTx(ctx, func(tx *store.Tx) error {
			return applyTerminal(tx, rec)
		}); err != nil {
			return run.Record{}, "", err
		}
	}
	return rec, "RESULT: done\n", nil
}

func TestReopenRampReconcilesPhantomAndDeadProbesOnPass(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a", "item-b")
	l.cfg.Lanes = []string{"lane-1", "lane-2"}
	l.cfg.Policy.Backends["fixture"] = Backend{Adapter: "/bin/true"}
	at := time.Now().UTC()
	l.cfg.Now = func() time.Time { return at }
	// A pass that finds nothing to dispatch waits for a trigger; the fixed clock must move on.
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		at = at.Add(l.fallbackReplanInterval())
		ch := make(chan time.Time, 1)
		ch <- at
		return ch, func() {}
	}

	reset := at.Add(time.Hour).Truncate(time.Second)
	report := filepath.Join(f.root, "quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", reset.Unix()))
	rec := run.Record{
		RunID:      "refused-run",
		ItemID:     "item-a",
		LaneID:     "lane-1",
		Backend:    "fixture",
		State:      run.StateExited,
		ExitCode:   code(1),
		StartedAt:  at.Format(time.RFC3339),
		FinishedAt: at.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{
			{Kind: "report", Ref: report},
		},
	}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.recordBackendWindow(ctx, rec); err != nil {
		t.Fatal(err)
	}

	// External probe-backend reopens the backend outside the loop.
	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}

	// Case A: phantom probe reservation with no matching live run or pending work.
	l.scale.reopenRamp.ObserveShut(map[string]bool{"fixture": true}, at)
	l.scale.reopenRamp.ObserveShut(map[string]bool{}, at.Add(time.Second))
	l.scale.reopenRamp.ReserveProbe("fixture", "phantom-run")
	if snap := l.scale.reopenRamp.Snapshot(); snap["fixture"] != 0 {
		t.Fatalf("expected reserved slot 0 before pass, got %v", snap)
	}

	var result LoopResult
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("pass failed: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != 1 {
		t.Fatalf("expected 1 probe dispatched after clearing phantom reservation, got %d", result.Dispatched)
	}
	c, ok := l.waitCompletion(hangGuard)
	if !ok {
		t.Fatal("dispatched run did not finish")
	}
	if stop, err := l.takeCompletion(c, &result); err != nil || stop != "" {
		t.Fatalf("takeCompletion: stop=%q err=%v", stop, err)
	}

	// Case B: dead/orphaned run present in store (started, not in l.active) still
	// holding a probe slot must be cleared on pass so ready items dispatch.
	l.scale.reopenRamp.ObserveShut(map[string]bool{"fixture": true}, at.Add(2*time.Second))
	l.scale.reopenRamp.ObserveShut(map[string]bool{}, at.Add(3*time.Second))
	fixtureWrite(t, f, func(tx *store.Tx) error {
		deadID := "dead-f3"
		if _, err := tx.Append(event.Event{
			Kind:       run.WorkerStartedKind,
			ObjectType: "run",
			ObjectID:   &deadID,
			At:         at.Add(3 * time.Second),
			Payload:    []byte(`{"run_id":"dead-f3","item_id":"item-a","lane_id":"lane-1","backend":"fixture"}`),
		}); err != nil {
			return err
		}
		return nil
	})
	l.scale.reopenRamp.ReserveProbe("fixture", "dead-f3")

	prevDispatched := result.Dispatched
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("pass after dead probe failed: stop=%q err=%v", stop, err)
	}
	if result.Dispatched != prevDispatched+1 {
		t.Fatalf("expected dispatch after clearing dead-f3 reservation, got dispatched=%d (prev=%d)", result.Dispatched, prevDispatched)
	}
	c2, ok := l.waitCompletion(hangGuard)
	if !ok {
		t.Fatal("second dispatched run did not finish")
	}
	if stop, err := l.takeCompletion(c2, &result); err != nil || stop != "" {
		t.Fatalf("takeCompletion 2: stop=%q err=%v", stop, err)
	}

	// Case C: a terminal clean probe record in state.db lifts the reopen gate on pass.
	l.scale.reopenRamp.ObserveShut(map[string]bool{"fixture": true}, at.Add(4*time.Second))
	l.scale.reopenRamp.ObserveShut(map[string]bool{}, at.Add(5*time.Second))
	l.scale.reopenRamp.ReserveProbe("fixture", "external-clean-probe")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return applyTerminal(tx, run.Record{
			RunID:      "external-clean-probe",
			ItemID:     "item-b",
			LaneID:     "lane-2",
			Backend:    "fixture",
			State:      run.StateExited,
			ExitCode:   code(0),
			StartedAt:  at.Add(5 * time.Second).Format(time.RFC3339),
			FinishedAt: at.Add(6 * time.Second).Format(time.RFC3339),
		})
	})
	if stop, err := l.pass(ctx, &result); err != nil || stop != "" {
		t.Fatalf("pass after terminal clean probe failed: stop=%q err=%v", stop, err)
	}
	if snap := l.scale.reopenRamp.Snapshot(); len(snap) != 0 {
		t.Fatalf("expected reopen gate lifted after terminal clean probe, got %v", snap)
	}
}

const reopenReviewBackend = "claude-low"

func reopenedReviewFixture(t *testing.T, ids ...string) (refusalLoopFixture, *Loop, *selectiveReleaseSteps) {
	t.Helper()
	f, l := passFixture(t, ids...)
	l.cfg.NoNotify = true
	l.cfg.ExitWhenDrained = false
	l.cfg.Policy.Seats = map[string]string{"review": reopenReviewBackend}
	l.cfg.Policy.Backends[reopenReviewBackend] = Backend{Adapter: "/bin/true"}
	at := l.cfg.Now()
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		for _, d := range f.decisions()[:2] {
			d.Workflow = &Workflow{Stages: []WorkflowStage{
				{ID: "build", Kind: "agent", Seat: "build", Access: "write"},
				{ID: "review", Kind: "agent", Seat: "review", Access: "read_only"},
			}}
			d.Attempt, d.NodeIndex, d.Seat = 1, 1, "review"
			d.Reason, d.NodeBaseSHA = "workflow-next-node", base
			d.RunRequest.RunID = "run-" + d.ItemID + "-a1-n2"
			d.RunRequest.Node, d.RunRequest.NodeID = "review", "review"
			d.RunRequest.Seat, d.RunRequest.Backend = "review", reopenReviewBackend
			if err := appendEffect(tx, nodeAdvancedKind, d.RunRequest.RunID, pendingWork{
				Decision: d, BaseSHA: base, Ready: true, LaneReleased: true,
				ParentRunID: "run-" + d.ItemID + "-a1-n1",
			}, at); err != nil {
				return err
			}
		}
		return nil
	})
	closeReviewBackend(t, f, l, ids[0])
	ctx := context.Background()
	if err := ProbeBackend(ctx, f.storePath, f.root, reopenReviewBackend, []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	_ = mustPlan(t, l)
	if slots, ok := l.scale.reopenRamp.Snapshot()[reopenReviewBackend]; !ok || slots != 1 {
		t.Fatalf("reopened review backend has %d probe slots (gated=%v), want 1", slots, ok)
	}
	steps := &selectiveReleaseSteps{recordingSteps: &recordingSteps{}, started: make(chan string, len(ids)),
		releaseByItem: make(map[string]chan struct{}), store: f.storePath}
	l.cfg.Steps = steps
	return f, l, steps
}

func closeReviewBackend(t *testing.T, f refusalLoopFixture, l *Loop, itemID string) {
	t.Helper()
	at := l.cfg.Now()
	ctx := context.Background()
	report := filepath.Join(f.root, "quota.report")
	writeForkFile(t, report, fmt.Sprintf("# run report\nrate limit kind: weekly\nfraction: 1\nstatus: rejected\nreset: %d\n---\n", at.Add(time.Hour).Unix()))
	rec := run.Record{RunID: "refused-review", ItemID: itemID, LaneID: "lane-1", Backend: reopenReviewBackend,
		State: run.StateExited, ExitCode: code(1), StartedAt: at.Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: report}}}
	fixtureWrite(t, f, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	if err := l.recordBackendWindow(ctx, rec); err != nil {
		t.Fatal(err)
	}
	_ = mustPlan(t, l)
}

func TestReopenProbePendingReviewRequiresMatchingCoordinatorOwner(t *testing.T) {
	for _, phase := range []string{"needs-stage", "staged"} {
		for _, owner := range []string{"unrelated", "run", "parallel-primary"} {
			t.Run(phase+"/"+owner, func(t *testing.T) {
				f, l, steps := reopenedReviewFixture(t, "item-a", "item-b", "old-probe")
				at := l.cfg.Now()
				d := f.decisions()[2]
				d.RunRequest.Backend = reopenReviewBackend
				primaryID := d.RunRequest.RunID
				probeID := primaryID
				if owner == "parallel-primary" {
					sibling := d
					req := *d.RunRequest
					req.RunID += "-sibling"
					sibling.RunRequest = &req
					d.Parallel = []Decision{sibling}
					probeID = req.RunID
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					return appendEffect(tx, nodeAdvancedKind, primaryID, pendingWork{Decision: d,
						NeedsStage: phase == "needs-stage", Staged: phase == "staged"}, at)
				})
				l.scale.reopenRamp.ReserveProbe(reopenReviewBackend, probeID)
				coord := &l.stageLaunch.Stage
				if phase == "staged" {
					coord = &l.stageLaunch.Launch
				}
				coord.Active = true
				coord.Runs = map[string]bool{"unrelated-run": true}
				if owner != "unrelated" {
					coord.Runs[primaryID] = true
				}
				plans := mustPlan(t, l)
				reviews := 0
				for _, p := range plans {
					if p.decision.ItemID != "item-a" && p.decision.ItemID != "item-b" {
						continue
					}
					reviews++
					if owner != "unrelated" && (p.decision.Action != ActionHold || p.decision.DeferredBy != "reopen-probe:"+reopenReviewBackend) {
						t.Fatalf("matching owner lost probe: %+v", p.decision)
					}
				}
				if reviews != 2 {
					t.Fatalf("planned %d pending reviews, want two", reviews)
				}
				if owner != "unrelated" {
					return
				}
				if slots := l.scale.reopenRamp.Snapshot()[reopenReviewBackend]; slots != 1 {
					t.Fatalf("unrelated %s coordinator pinned the probe (slots=%d)", phase, slots)
				}
				// Let the inline dispatcher stage the real reviews; the unrelated
				// coordinator above served only as the reconciliation stimulus.
				coord.Active, coord.Runs = false, nil
				exerciseReopenReviewPasses(t, f, l, steps, 1)
			})
		}
	}
}

func TestReopenProbeReservationSurvivesCoordinatorHandoffs(t *testing.T) {
	f, l, steps := reopenedReviewFixture(t, "item-a", "item-b")
	l.mu.Lock()
	l.stageLaunch.Stage.Active = true
	l.stageLaunch.Launch.Active = true
	l.mu.Unlock()
	// Run the coordinator scans explicitly to hold each handoff open.
	ctx, cancel := context.WithTimeout(t.Context(), hangGuard)
	defer func() {
		cancel()
		l.stageLaunch.StageWG.Wait()
		l.stageLaunch.LaunchWG.Wait()
		l.workers.Wait()
	}()
	steps.releaseByItem["item-a"] = make(chan struct{})
	steps.releaseByItem["item-b"] = make(chan struct{})
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		ch := make(chan time.Time, 1)
		ch <- l.cfg.Now().Add(l.fallbackReplanInterval())
		return ch, func() {}
	}
	var result LoopResult
	if stop, err := l.passMode(ctx, &result); err != nil || stop != "" {
		t.Fatalf("claim review probe: stop=%q err=%v", stop, err)
	}
	assertHeld := func(phase string) {
		t.Helper()
		var held int
		for _, p := range mustPlan(t, l) {
			if p.decision.Action == ActionHold && p.decision.DeferredBy == "reopen-probe:"+reopenReviewBackend {
				held++
			}
		}
		if slots, ok := l.scale.reopenRamp.Snapshot()[reopenReviewBackend]; !ok || slots != 0 || held != 1 {
			t.Fatalf("%s: slots=%d gated=%v held reviews=%d, want reserved probe and one held review", phase, slots, ok, held)
		}
	}
	assertHeld("awaiting stage scan")
	l.scanAndStage(ctx, &result)
	l.stageLaunch.StageWG.Wait()
	assertHeld("awaiting launch scan")
	l.scanAndLaunch(ctx, &result)
	select {
	case <-steps.started:
	case <-ctx.Done():
		t.Fatal("coordinators did not launch the probe")
	}
	assertHeld("running")
	fixtureRead(t, f, func(r *store.Reader) error {
		events, err := r.EventsOfKind(0, dispatchStagedKind)
		if err == nil && len(events) != 1 {
			t.Errorf("staged %d reviews, want one", len(events))
		}
		return err
	})
}
