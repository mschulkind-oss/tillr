package escalation

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func escalationStore(t *testing.T, ctx context.Context) *store.Store {
	t.Helper()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE escalations (item_id TEXT PRIMARY KEY, escalation_state TEXT NOT NULL, generation INTEGER NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO escalations (item_id, escalation_state, generation) VALUES ('item-1', 'worker', 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return s
}

func escalationRow(t *testing.T, ctx context.Context, s *store.Store) (state string, gen int64) {
	t.Helper()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT escalation_state, generation FROM escalations WHERE item_id = 'item-1'`).Scan(&state, &gen)
	}); err != nil {
		t.Fatal(err)
	}
	return state, gen
}

var gitLandingPath = []string{"worker", "designer", "owner"}

func TestEscalationDeclarationDerivesRungAndHoldEdges(t *testing.T) {
	d := EscalationDeclaration("escalations", gitLandingPath, []string{"hold:upstream-api-down"})
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, edge := range [][2]string{
		{"worker", "designer"}, {"designer", "owner"}, {"worker", "owner"},
		{"designer", "hold:upstream-api-down"}, {"hold:upstream-api-down", "owner"},
		{"hold:upstream-api-down", "worker"}, {"hold:upstream-api-down", "designer"},
	} {
		if _, ok := d.Edge(edge[0], edge[1]); !ok {
			t.Fatalf("missing edge %s -> %s", edge[0], edge[1])
		}
	}
	if _, ok := d.Edge("owner", "worker"); ok {
		t.Fatal("owner -> worker walks backward along the path: want no edge")
	}
	if !slices.Equal(d.Initial, []string{"worker"}) {
		t.Fatalf("initial = %v, want [worker]", d.Initial)
	}
}

func TestEscalationMoveTxPromotesOnceAtExpectedGeneration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	s := escalationStore(t, ctx)
	d := EscalationDeclaration("escalations", gitLandingPath, []string{"hold:upstream-api-down"})
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return EscalationMoveTx(tx, d, statemachine.Request{ID: "item-1", From: "worker", To: "designer", ExpectedGen: 0, At: now})
	}); err != nil {
		t.Fatal(err)
	}
	if state, gen := escalationRow(t, ctx, s); state != "designer" || gen != 1 {
		t.Fatalf("after promotion: state %q gen %d, want designer gen 1", state, gen)
	}

	// A second event that read generation 0 must not promote the row again.
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return EscalationMoveTx(tx, d, statemachine.Request{ID: "item-1", From: "worker", To: "designer", ExpectedGen: 0, At: now})
	})
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("stale promotion: err = %v, want RefusalError", err)
	}
	if state, gen := escalationRow(t, ctx, s); state != "designer" || gen != 1 {
		t.Fatalf("stale promotion changed row: state %q gen %d", state, gen)
	}
}

func TestEscalationDeclarationEmptyPathHasNoInitialRung(t *testing.T) {
	d := EscalationDeclaration("escalations", nil, []string{"hold:upstream-api-down"})
	if len(d.Initial) != 0 {
		t.Fatalf("initial = %v, want none", d.Initial)
	}
	if err := d.Validate(); err == nil {
		t.Fatal("empty path declaration validates: want an error for the missing initial state")
	}
}

func TestEscalationDeclarationDeduplicatesHolds(t *testing.T) {
	const hold = "hold:upstream-api-down"
	d := EscalationDeclaration("escalations", gitLandingPath, []string{hold, hold, "designer"})
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"worker", "designer", "owner", hold}; !slices.Equal(d.States, want) {
		t.Fatalf("states = %v, want %v", d.States, want)
	}
	single := EscalationDeclaration("escalations", gitLandingPath, []string{hold})
	if len(d.Edges) != len(single.Edges) {
		t.Fatalf("duplicate holds gave %d edges, want %d", len(d.Edges), len(single.Edges))
	}
}

func TestEscalationMoveTxRefusesUndeclaredEdge(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	s := escalationStore(t, ctx)
	d := EscalationDeclaration("escalations", gitLandingPath, nil)

	// owner is terminal: no edge leaves it, so a move off owner is refused.
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return EscalationMoveTx(tx, d, statemachine.Request{ID: "item-1", From: Owner, To: "worker", ExpectedGen: 0})
	})
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("move off owner: err = %v, want RefusalError", err)
	}
	if state, gen := escalationRow(t, ctx, s); state != "worker" || gen != 0 {
		t.Fatalf("refused move changed row: state %q gen %d", state, gen)
	}
}

func TestEscalationMoveTxHoldTimeoutCannotClobberClearedHold(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	s := escalationStore(t, ctx)
	const hold = "hold:upstream-api-down"
	d := EscalationDeclaration("escalations", gitLandingPath, []string{hold})

	// Activate the hold from worker: the row is at hold, generation 1.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return EscalationMoveTx(tx, d, statemachine.Request{ID: "item-1", From: "worker", To: hold, ExpectedGen: 0})
	}); err != nil {
		t.Fatal(err)
	}
	// The hold clears at generation 1 and resumes worker.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return EscalationMoveTx(tx, d, statemachine.Request{ID: "item-1", From: hold, To: "worker", ExpectedGen: 1})
	}); err != nil {
		t.Fatalf("clear hold: %v", err)
	}
	// The hold timeout read generation 1 before the clear, so it must be refused.
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return EscalationMoveTx(tx, d, statemachine.Request{ID: "item-1", From: hold, To: Owner, ExpectedGen: 1})
	})
	var refusal *statemachine.RefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("stale hold timeout: err = %v, want RefusalError", err)
	}
	if refusal.Reason != "row is not at the expected state and generation" {
		t.Fatalf("stale hold timeout reason = %q", refusal.Reason)
	}
	if state, gen := escalationRow(t, ctx, s); state != "worker" || gen != 2 {
		t.Fatalf("stale hold timeout changed row: state %q gen %d, want worker gen 2", state, gen)
	}
}

func TestEscalationMoveTxConcurrentHoldWritersOneWins(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	s := escalationStore(t, ctx)
	const hold = "hold:upstream-api-down"
	d := EscalationDeclaration("escalations", gitLandingPath, []string{hold})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return EscalationMoveTx(tx, d, statemachine.Request{ID: "item-1", From: "worker", To: hold, ExpectedGen: 0})
	}); err != nil {
		t.Fatal(err)
	}

	// Three writers read the hold at generation 1 and race to move it: a timeout
	// promotes to owner, a clear and a failure both resume worker.
	writers := []statemachine.Request{
		{ID: "item-1", From: hold, To: Owner, ExpectedGen: 1},
		{ID: "item-1", From: hold, To: "worker", ExpectedGen: 1},
		{ID: "item-1", From: hold, To: "worker", ExpectedGen: 1},
	}
	errs := make([]error, len(writers))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, req := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = s.WriteTx(ctx, func(tx *store.Tx) error {
				return EscalationMoveTx(tx, d, req)
			})
		}()
	}
	close(start)
	wg.Wait()

	wins := 0
	for i, err := range errs {
		if err == nil {
			wins++
			continue
		}
		var refusal *statemachine.RefusalError
		if !errors.As(err, &refusal) || refusal.Reason != "row is not at the expected state and generation" {
			t.Fatalf("writer %d: err = %v, want generation-mismatch RefusalError", i, err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d writers succeeded, want exactly 1", wins)
	}
	if state, gen := escalationRow(t, ctx, s); gen != 2 || (state != Owner && state != "worker") {
		t.Fatalf("after race: state %q gen %d, want one move to gen 2", state, gen)
	}
}
