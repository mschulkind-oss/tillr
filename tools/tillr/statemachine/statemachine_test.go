package statemachine_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/statemachine"
	"github.com/mschulkind-oss/tillr/store"
)

func decl() statemachine.Declaration {
	return statemachine.Declaration{
		Table: "things", IDColumn: "id", StateColumn: "state", GenerationColumn: "generation",
		States:      []string{"a", "b", "c"},
		Initial:     []string{"a"},
		Terminal:    []string{"c"},
		Reclaimable: []string{"c"},
		Edges:       []statemachine.Edge{{From: "a", To: "b"}, {From: "b", To: "c"}},
	}
}

func TestDeclaredValidation(t *testing.T) {
	bad := map[string]func(*statemachine.Declaration){
		"no states":       func(d *statemachine.Declaration) { d.States = nil },
		"no initial":      func(d *statemachine.Declaration) { d.Initial = nil },
		"initial outside": func(d *statemachine.Declaration) { d.Initial = []string{"z"} },
		"terminal":        func(d *statemachine.Declaration) { d.Terminal = []string{"z"} },
		"reclaimable":     func(d *statemachine.Declaration) { d.Reclaimable = []string{"z"} },
		"edge outside":    func(d *statemachine.Declaration) { d.Edges = append(d.Edges, statemachine.Edge{From: "a", To: "z"}) },
		"identifier":      func(d *statemachine.Declaration) { d.Table = "x; DROP" },
	}
	for name, mutate := range bad {
		d := decl()
		mutate(&d)
		if _, err := statemachine.Compile(d); err == nil {
			t.Errorf("%s: compiled", name)
		}
	}
	if err := decl().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCompileDeterministic(t *testing.T) {
	a, err := statemachine.Compile(decl())
	if err != nil {
		t.Fatal(err)
	}
	d := decl()
	d.Edges = []statemachine.Edge{d.Edges[1], d.Edges[0]}
	b, _ := statemachine.Compile(d)
	if strings.Join(a.Triggers, "\n") != strings.Join(b.Triggers, "\n") || a.StateColumn != b.StateColumn {
		t.Fatalf("edge order changed the DDL:\n%v\n%v", a, b)
	}
	if !strings.Contains(a.StateColumn, "NOT NULL CHECK (state IN ('a', 'b', 'c'))") || len(a.Triggers) != 3 {
		t.Fatalf("unexpected DDL: %+v", a)
	}
}

func fixture(t *testing.T, d statemachine.Declaration) *store.Store {
	t.Helper()
	ctx := context.Background()
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ddl, err := statemachine.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		stmts := append([]string{"CREATE TABLE things (id TEXT PRIMARY KEY, " + ddl.StateColumn + ", " + ddl.GenerationColumn + ")"}, ddl.Triggers...)
		for _, q := range stmts {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		_, err := tx.Exec("INSERT INTO things (id, state) VALUES ('x', 'a')")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func row(t *testing.T, s *store.Store) (state string, gen int64) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return tx.QueryRow("SELECT state, generation FROM things WHERE id='x'").Scan(&state, &gen)
	})
	if err != nil {
		t.Fatal(err)
	}
	return
}

func count(t *testing.T, s *store.Store, kind string) (n int) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return tx.QueryRow("SELECT count(*) FROM events WHERE kind = ?", kind).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	return
}

func TestTransitionMovesAndCountsGeneration(t *testing.T) {
	s := fixture(t, decl())
	req := statemachine.Request{ID: "x", From: "a", To: "b", ExpectedGen: 0, At: time.Unix(1, 0)}
	if err := statemachine.Transition(context.Background(), s, decl(), req); err != nil {
		t.Fatal(err)
	}
	if st, g := row(t, s); st != "b" || g != 1 {
		t.Fatalf("row = %s/%d", st, g)
	}
	if n := count(t, s, statemachine.TransitionKind); n != 1 {
		t.Fatalf("transition events = %d", n)
	}
}

func TestTransitionAdvancesGenerationOnDeclaredSelfEdge(t *testing.T) {
	ctx := context.Background()
	d := decl()
	s := fixture(t, d)
	req := statemachine.Request{ID: "x", From: "a", To: "a", ExpectedGen: 0, At: time.Unix(1, 0)}
	var refusal *statemachine.RefusalError
	if err := statemachine.Transition(ctx, s, d, req); !errors.As(err, &refusal) {
		t.Fatalf("undeclared self-edge: %v, want refusal", err)
	}
	d.Edges = append(d.Edges, statemachine.Edge{From: "a", To: "a"})
	if err := statemachine.Transition(ctx, s, d, req); err != nil {
		t.Fatal(err)
	}
	if st, gen := row(t, s); st != "a" || gen != 1 {
		t.Fatalf("row = %s/%d, want a/1", st, gen)
	}
	if n := count(t, s, statemachine.TransitionKind); n != 1 {
		t.Fatalf("transition events = %d, want 1", n)
	}
}

func TestTransitionRefusals(t *testing.T) {
	guardErr := errors.New("no")
	g := decl()
	g.Edges[0].Guard = func(*store.Tx, string, string, string) error { return guardErr }
	cases := map[string]struct {
		d   statemachine.Declaration
		req statemachine.Request
	}{
		"undeclared edge": {decl(), statemachine.Request{ID: "x", From: "a", To: "c"}},
		"guard":           {g, statemachine.Request{ID: "x", From: "a", To: "b"}},
		"stale gen":       {decl(), statemachine.Request{ID: "x", From: "a", To: "b", ExpectedGen: 7}},
		"stale state":     {decl(), statemachine.Request{ID: "x", From: "b", To: "c"}},
	}
	for name, c := range cases {
		s := fixture(t, c.d)
		err := statemachine.Transition(context.Background(), s, c.d, c.req)
		var refusal *statemachine.RefusalError
		if !errors.As(err, &refusal) {
			t.Fatalf("%s: err = %v", name, err)
		}
		if st, gen := row(t, s); st != "a" || gen != 0 {
			t.Errorf("%s: row changed to %s/%d", name, st, gen)
		}
		if n := count(t, s, statemachine.RefusedKind); n != 1 {
			t.Errorf("%s: refused events = %d", name, n)
		}
		if n := count(t, s, statemachine.TransitionKind); n != 0 {
			t.Errorf("%s: transition events = %d", name, n)
		}
	}
}

func TestRefusalErrorNamesMove(t *testing.T) {
	e := &statemachine.RefusalError{Table: "things", Req: statemachine.Request{ID: "x", From: "a", To: "c"}, Reason: "undeclared edge"}
	if !strings.Contains(e.Error(), "a -> c") {
		t.Fatal(e.Error())
	}
}

func TestCompileTriggersRefuseDirectSQL(t *testing.T) {
	s := fixture(t, decl())
	exec := func(q string) error {
		return s.WriteTx(context.Background(), func(tx *store.Tx) error { _, err := tx.Exec(q); return err })
	}
	for _, q := range []string{
		"UPDATE things SET state='c'",
		"UPDATE things SET state='zzz'",
		"INSERT INTO things (id, state) VALUES ('y', 'b')",
		"DELETE FROM things",
	} {
		if err := exec(q); err == nil {
			t.Errorf("%s: accepted", q)
		}
	}
	if err := exec("UPDATE things SET state='b'"); err != nil {
		t.Errorf("declared edge refused: %v", err)
	}
}
