package planner

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

func TestAuxiliaryBreakersCapEachBypassByStableFingerprint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := "item-a"
	cases := []struct {
		family, fingerprint, outcome string
		ceiling                      int
	}{
		{"split-call", "split-fp", "failure", 2},
		{"rewrite-call", "rewrite-fp", "failure", 2},
		{"filing-read", "filing-fp", "failure", 1},
		{"repeated-unfixed", "criterion-fp", "escalation", 2},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,seat,rank,intake_source,updated_at) VALUES(?,'a','in-queue','build','a','request',1)`, id); err != nil {
			return err
		}
		for _, tc := range cases {
			for n := 0; n < tc.ceiling; n++ {
				payload := fmt.Sprintf(`{"family":%q,"fingerprint":%q,"outcome":%q}`, tc.family, tc.fingerprint, tc.outcome)
				if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(1,?,?,?,?)`, AuxiliaryAttemptKind, "item", id, payload); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var counts map[string]map[string]int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		counts, err = readAuxiliaryAttemptCounts(r, []string{id})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := &planner{auxiliaryAttempts: counts}
	for _, tc := range cases {
		if !p.AuxiliaryCapReached(id, tc.family, tc.fingerprint, tc.outcome, tc.ceiling) {
			t.Errorf("%s did not trip at %d", tc.family, tc.ceiling)
		}
		if p.AuxiliaryCapReached(id, tc.family, "different", tc.outcome, tc.ceiling) {
			t.Errorf("%s cap crossed fingerprints", tc.family)
		}
	}
}

func TestExplicitRetryResetsAuxiliaryGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
 (1,?,'item','item-a','{"family":"split-call","fingerprint":"fp","outcome":"failure"}'),
 (2,?,'item','item-a','{}')`, AuxiliaryAttemptKind, "drain.retry"); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(3,?,'item','item-a','{"family":"split-call","fingerprint":"fp","outcome":"failure"}')`, AuxiliaryAttemptKind)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var counts map[string]map[string]int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		counts, err = readAuxiliaryAttemptCounts(r, []string{"item-a"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := &planner{auxiliaryAttempts: counts}
	if got := p.AuxiliaryFailureCount("item-a", "split-call", "fp", "failure"); got != 1 {
		t.Fatalf("failures after retry = %d, want 1", got)
	}
}

func TestDesignDiagnosisDoesNotResetRepeatedUnfixedCeiling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
 (1,?,'item','item-a','{"family":"repeated-unfixed","fingerprint":"fp","outcome":"escalation"}'),
 (2,'drain.retry.design','item','item-a','{"requested_by":"design"}'),
 (3,?,'item','item-a','{"family":"repeated-unfixed","fingerprint":"fp","outcome":"escalation"}')`, AuxiliaryAttemptKind, AuxiliaryAttemptKind)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var counts map[string]map[string]int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		counts, err = readAuxiliaryAttemptCounts(r, []string{"item-a"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := &planner{auxiliaryAttempts: counts}
	if !p.AuxiliaryCapReached("item-a", "repeated-unfixed", "fp", "escalation", 2) {
		t.Fatal("automatic design diagnosis reset the repeated-unfixed ceiling")
	}
}

func TestRunRecoveryGrantResetsAuxiliaryGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES
 (1,?,'item','item-a','{"family":"split-call","fingerprint":"fp","outcome":"failure"}'),
 (2,?,'item','item-a','{"family":"split-call","fingerprint":"fp","outcome":"failure"}'),
 (3,?,'item','item-a','{"run_id":"run-item-a-a1-n1","investigation_id":"inv-1"}'),
 (4,?,'item','item-a','{"family":"split-call","fingerprint":"fp","outcome":"failure"}')`,
			AuxiliaryAttemptKind, AuxiliaryAttemptKind, runhistory.RunRecoveryGrantKind, AuxiliaryAttemptKind)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var counts map[string]map[string]int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		counts, err = readAuxiliaryAttemptCounts(r, []string{"item-a"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	p := &planner{auxiliaryAttempts: counts}
	if got := p.AuxiliaryFailureCount("item-a", "split-call", "fp", "failure"); got != 1 {
		t.Fatalf("failures after run-recovery grant = %d, want 1", got)
	}
	if p.AuxiliaryCapReached("item-a", "split-call", "fp", "failure", 2) {
		t.Fatal("auxiliary ceiling remained tripped after run-recovery grant")
	}
}
