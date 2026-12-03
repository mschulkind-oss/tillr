package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr/store"
)

func TestRecordGateJudgmentSideDutyAlarms(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	steps := &ProcessSteps{
		Root:  f.root,
		Store: l.cfg.Store,
		Now:   l.cfg.Now,
	}

	// Write gate.verdict.json with output_read_error (G9) and no gate.spans.json (D19).
	runID := "run-side-duty-1"
	runDir := filepath.Join(f.root, ".tillr", "loop", runID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	verdict := map[string]any{
		"record_version": 1,
		"producer":       map[string]any{"system": "tillr"},
		"kind":           "gate.verdict",
		"payload": map[string]any{
			"verdict_id": "v-1",
			"checks": []map[string]any{
				{
					"check_id":          "unit",
					"result":            "pass",
					"output_read_error": "reading check output tail: I/O error",
				},
			},
		},
	}
	verdictBytes, err := json.Marshal(verdict)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, GateVerdictRecord), verdictBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	planBytes, err := json.Marshal(map[string]any{"record_version": 1, "producer": map[string]any{"system": "tillr"}, "kind": "gate.plan", "payload": map[string]any{"checks": []string{"unit"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, GatePlanRecord), planBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	cand := Candidate{RunID: runID, TickID: "tick-1"}
	if err := steps.recordGateJudgment(ctx, cand, gateStepJudgment{
		TickID:   "tick-1",
		Run:      runRef{RunID: runID},
		Outcome:  "pass",
		Program:  []string{"tillr-gate"},
		ExitCode: 0,
	}); err != nil {
		t.Fatalf("recordGateJudgment failed: %v", err)
	}

	var active []alarms.Alarm
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		active, err = alarms.Read(r, l.cfg.Now(), nil)
		return err
	})
	seen := map[string]bool{}
	for _, a := range active {
		if a.Kind == alarms.SideDutyFailed {
			seen[a.Backend] = true
		}
	}
	if !seen["gate-spans"] {
		t.Fatalf("expected gate-spans alarm, got %+v", active)
	}
	if !seen["watchdog-output"] {
		t.Fatalf("expected watchdog-output alarm, got %+v", active)
	}

	// Next judgment with readable spans and no output_read_error clears both alarms.
	runID2 := "run-side-duty-2"
	runDir2 := filepath.Join(f.root, ".tillr", "loop", runID2)
	if err := os.MkdirAll(runDir2, 0o755); err != nil {
		t.Fatal(err)
	}
	verdict2, _ := json.Marshal(map[string]any{
		"record_version": 1,
		"producer":       map[string]any{"system": "tillr"},
		"kind":           "gate.verdict",
		"payload": map[string]any{
			"verdict_id": "v-2",
			"checks":     []map[string]any{{"check_id": "unit", "result": "pass"}},
		},
	})
	_ = os.WriteFile(filepath.Join(runDir2, GateVerdictRecord), verdict2, 0o644)
	_ = os.WriteFile(filepath.Join(runDir2, GatePlanRecord), planBytes, 0o644)
	spans2, _ := json.Marshal(gateSpansFile{CheckSpans: []gateSpan{{CheckID: "unit", Status: "pass"}}})
	_ = os.WriteFile(filepath.Join(runDir2, GateSpansFile), spans2, 0o644)

	if err := steps.recordGateJudgment(ctx, Candidate{RunID: runID2, TickID: "tick-2"}, gateStepJudgment{
		TickID:   "tick-2",
		Run:      runRef{RunID: runID2},
		Outcome:  "pass",
		Program:  []string{"tillr-gate"},
		ExitCode: 0,
	}); err != nil {
		t.Fatalf("second recordGateJudgment failed: %v", err)
	}
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		active, err = alarms.Read(r, l.cfg.Now(), nil)
		return err
	})
	for _, a := range active {
		if a.Kind == alarms.SideDutyFailed && (a.Backend == "gate-spans" || a.Backend == "watchdog-output") {
			t.Fatalf("expected gate-spans and watchdog-output alarms to clear, got %+v", active)
		}
	}
}

func TestLoopBuildMetadataAndSpendSideDutyAlarms(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")

	origReadBuildStamp := readBuildStamp
	origCheck := buildStampTestCheck
	t.Cleanup(func() {
		readBuildStamp = origReadBuildStamp
		buildStampTestCheck = origCheck
	})
	buildStampTestCheck = true
	readBuildStamp = func() BuildStamp {
		return BuildStamp{Digest: "deadbeef1234"} // Missing Executable
	}

	l.build = readBuildStamp()
	if missing := l.build.MissingMetadata(); len(missing) != 1 || missing[0] != "executable" {
		t.Fatalf("MissingMetadata = %v, want [executable]", missing)
	}
	l.checkBuildMetadata(ctx)
	l.recordSideDutyFailure(ctx, "spend-report", "loop 24h spend report unavailable: test error")
	l.recordSideDutyFailure(ctx, "heavy-landing-count", "heavy landing count unavailable: test error")
	l.recordSideDutyFailure(ctx, "heavy-log", "could not open heavy log: permission denied")
	l.recordSideDutyFailure(ctx, "rolling-log", "could not create rolling log dir: permission denied")

	var active []alarms.Alarm
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		active, err = alarms.Read(r, l.cfg.Now(), nil)
		return err
	})
	want := map[string]bool{
		"build-metadata":      false,
		"spend-report":        false,
		"heavy-landing-count": false,
		"heavy-log":           false,
		"rolling-log":         false,
	}
	for _, a := range active {
		if a.Kind == alarms.SideDutyFailed {
			if _, ok := want[a.Backend]; ok {
				want[a.Backend] = true
			}
		}
	}
	for duty, got := range want {
		if !got {
			t.Fatalf("missing side-duty alarm for %s in %+v", duty, active)
		}
	}
}

func TestLoopBuildMetadataDegradesCleanlyWithoutVCS(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")

	origCheck := buildStampTestCheck
	t.Cleanup(func() {
		buildStampTestCheck = origCheck
	})
	buildStampTestCheck = true

	// Pre-existing build-metadata alarm (e.g. from an older binary) should clear when
	// running a pack-built binary that has Digest and Executable but no VCS metadata.
	l.recordSideDutyFailure(ctx, "build-metadata", "build stamp missing metadata: revision, time")

	l.build = BuildStamp{
		Digest:     "deadbeef1234",
		Executable: "/home/user/.cache/tillr/bin/tillr-drain-abc",
	}
	if missing := l.build.MissingMetadata(); len(missing) != 0 {
		t.Fatalf("MissingMetadata = %v, want empty for pack-built stamp without VCS", missing)
	}
	l.checkBuildMetadata(ctx)

	var active []alarms.Alarm
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		active, err = alarms.Read(r, l.cfg.Now(), nil)
		return err
	})
	for _, a := range active {
		if a.Kind == alarms.SideDutyFailed && a.Backend == "build-metadata" {
			t.Fatalf("expected no build-metadata alarm for pack-built stamp without VCS, got %+v", a)
		}
	}

	// Missing Executable still latches build-metadata.
	l.build = BuildStamp{Digest: "deadbeef1234"}
	l.checkBuildMetadata(ctx)
	fixtureRead(t, f, func(r *store.Reader) error {
		var err error
		active, err = alarms.Read(r, l.cfg.Now(), nil)
		return err
	})
	found := false
	for _, a := range active {
		if a.Kind == alarms.SideDutyFailed && a.Backend == "build-metadata" {
			found = true
			if a.Cause != "build stamp missing metadata: executable" {
				t.Fatalf("alarm cause = %q, want %q", a.Cause, "build stamp missing metadata: executable")
			}
		}
	}
	if !found {
		t.Fatalf("expected build-metadata alarm when executable is missing, got %+v", active)
	}
}
