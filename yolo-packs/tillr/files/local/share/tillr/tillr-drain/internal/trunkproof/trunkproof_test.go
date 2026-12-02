package trunkproof

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func TestTrunkProofMachineTransitionsAndDescendantClear(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	storePath := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Ensure tip starts unproved at proof_epoch = 1.
	var epoch int64
	var state string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		epoch, state, err = EnsureTip(tx, "sha-red", now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if epoch != 1 || state != StateUnproved {
		t.Fatalf("EnsureTip = (%d, %q), want (1, %q)", epoch, state, StateUnproved)
	}

	// Move unproved -> proving -> failed at matching epochs.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return Transition(tx, "sha-red", StateUnproved, StateProving, 1, now.Add(time.Second))
	}); err != nil {
		t.Fatal(err)
	}
	// Stale epoch 1 must be refused.
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		return Transition(tx, "sha-red", StateProving, StateFailed, 1, now.Add(2*time.Second))
	})
	var refErr *statemachine.RefusalError
	if !errors.As(err, &refErr) {
		t.Fatalf("stale Transition err = %v, want *statemachine.RefusalError", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return Transition(tx, "sha-red", StateProving, StateFailed, 2, now.Add(2*time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	// Record a descendant tip reaching proved.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := RecordState(tx, "sha-descendant", StateProving, now.Add(3*time.Second)); err != nil {
			return err
		}
		return RecordState(tx, "sha-descendant", StateProved, now.Add(4*time.Second))
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		// Unproved tip cannot clear trunk-red hold.
		ok, err := CanClearTrunkRedHold(r, "sha-red", "sha-red", nil)
		if err != nil || ok {
			t.Fatalf("failed tip CanClearTrunkRedHold = (%v, %v), want (false, nil)", ok, err)
		}
		// Non-descendant proved tip cannot clear trunk-red hold.
		ok, err = CanClearTrunkRedHold(r, "sha-red", "sha-descendant", func(a, d string) (bool, error) {
			return false, nil
		})
		if err != nil || ok {
			t.Fatalf("non-descendant CanClearTrunkRedHold = (%v, %v), want (false, nil)", ok, err)
		}
		// Descendant proved tip clears trunk-red hold deterministically.
		ok, err = CanClearTrunkRedHold(r, "sha-red", "sha-descendant", func(a, d string) (bool, error) {
			return a == "sha-red" && d == "sha-descendant", nil
		})
		if err != nil || !ok {
			t.Fatalf("descendant proved CanClearTrunkRedHold = (%v, %v), want (true, nil)", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
