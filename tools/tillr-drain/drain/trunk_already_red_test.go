package drain

import (
	"context"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkAlreadyRedAcquitsWithAccompanyingGateWrapperTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("disjoint_pass_inherited_with_wrapper_timeout", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"go-test-tillr"}}},
		}
		l.cfg.Steps = steps
		c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"go-test-tillr", "gate:tillr-gate"},
			CandidateChangedPaths: []string{"docs/guide.md"},
			CheckReads:            map[string][]string{"go-test-tillr": {"tools/tillr/"}},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != GatePassedInherited || held {
			t.Fatalf("settleTrunkAlreadyRed = (%q, held=%v), want (%q, false)", out, held, GatePassedInherited)
		}
	})

	t.Run("intersecting_acquit_with_wrapper_timeout", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		s, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES('item-1','in-queue','item 1',1)`)
			return err
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"go-test-tillr"}}},
		}
		l.cfg.Steps = steps
		c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"go-test-tillr", "gate:tillr-gate"},
			CandidateChangedPaths: []string{"tools/tillr/main.go"},
			CheckReads:            map[string][]string{"go-test-tillr": {"tools/tillr/"}},
		}
		res := &LoopResult{}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, res)
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != "" || !held || res.TrunkAcquitted != 1 {
			t.Fatalf("settleTrunkAlreadyRed = (%q, held=%v, acq=%d), want (\"\", true, 1)", out, held, res.TrunkAcquitted)
		}
	})

	t.Run("wrapper_only_timeout_does_not_acquit", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"go-test-tillr"}}},
		}
		l.cfg.Steps = steps
		c := Candidate{ItemID: "item-1", BaseSHA: base, RunID: "run-1"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"gate:tillr-gate"},
			CandidateChangedPaths: []string{"docs/guide.md"},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != "" || held {
			t.Fatalf("wrapper-only timeout acquitted: out=%q held=%v, want (\"\", false)", out, held)
		}
	})
}

func TestTrunkAlreadyRedHeavyRepairNotHeldByUnrelatedRedCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("two_red_checks_heavy_repair_A_not_blocked_by_unrelated_B", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		// Both check-A and check-B are red on trunk.
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"check-A", "check-B"}}},
		}
		l.cfg.Steps = steps

		// heavy-repair-check-a fixed check-A; only unrelated check-B fails in the gate,
		// even with overlapping/broad reads ("."). It must land via pass-inherited and
		// never be held blocked on check-B (preventing mutual-acquittal deadlock).
		c := Candidate{ItemID: "heavy-repair-check-a", BaseSHA: base, RunID: "run-repair-a"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"check-B"},
			CandidateChangedPaths: []string{"pkg/shared/a.go"},
			CheckReads:            map[string][]string{"check-B": {"."}},
		}
		res := &LoopResult{}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, res)
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != GatePassedInherited || held || res.TrunkAcquitted != 0 {
			t.Fatalf("heavy-repair-check-a on unrelated red check-B: out=%q held=%v acq=%d, want (%q, false, 0)",
				out, held, res.TrunkAcquitted, GatePassedInherited)
		}
	})

	t.Run("heavy_repair_A_not_acquitted_on_own_target_check_A", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"check-A", "check-B"}}},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: "heavy-repair-check-a", BaseSHA: base, RunID: "run-repair-a"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"check-A"},
			CandidateChangedPaths: []string{"pkg/shared/a.go"},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != "" || held {
			t.Fatalf("heavy-repair-check-a on its own target check-A: out=%q held=%v, want (\"\", false)", out, held)
		}
	})

	t.Run("trunk_repair_flag_item_not_blocked_by_unrelated_red_check", func(t *testing.T) {
		f, l := oqgp7Fixture(t)
		base := runGit(t, f.root, "rev-parse", TrunkRef)
		s, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id,state,title,trunk_repair,updated_at) VALUES('item-trunk-repair','in-queue','fix check-A',1,1)`)
			return err
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()
		steps := &oqgp7ReplaySteps{
			recordingSteps: &recordingSteps{},
			storePath:      f.storePath,
			replays:        map[string]ReplayOutcome{base: {Known: true, Red: []string{"check-A", "check-B"}}},
		}
		l.cfg.Steps = steps

		c := Candidate{ItemID: "item-trunk-repair", BaseSHA: base, RunID: "run-tr"}
		gate := GateOutcome{
			Outcome:               GateFailed,
			FailingChecks:         []string{"check-B"},
			CandidateChangedPaths: []string{"pkg/shared/a.go"},
			CheckReads:            map[string][]string{"check-B": {"."}},
		}
		out, held, err := l.settleTrunkAlreadyRed(ctx, &c, gate, &LoopResult{})
		if err != nil {
			t.Fatalf("settleTrunkAlreadyRed: %v", err)
		}
		if out != GatePassedInherited || held {
			t.Fatalf("trunk_repair item on unrelated red check-B: out=%q held=%v, want (%q, false)",
				out, held, GatePassedInherited)
		}
	})
}
