package dst

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func fixedCase() Case {
	return Case{Schema: 1, FixtureVersion: 1, Scenario: "control", ID: "two-turns", MaxSteps: 2, Checks: []string{"lease"}, Actions: []Action{{Actor: "a", Op: "start"}, {Actor: "b", Op: "observe", Arg: "lane", Round: 1}}}
}
func enabled(o Observation) []Action {
	switch o.Barrier {
	case "ready":
		return fixedCase().Actions[:1]
	case "started":
		return fixedCase().Actions[1:]
	}
	return nil
}
func leaseCheck(_ Case, turns []Turn) []Finding {
	if len(turns[len(turns)-1].Lanes) == 0 {
		return []Finding{{"lease", "unverified", "missing lease witness"}}
	}
	return []Finding{{Code: "lease", Outcome: "pass"}}
}

type control struct {
	run    string
	seq    int64
	calls  int
	change func(*Observation)
}

func (a *control) Start(context.Context) (Observation, error) {
	return Observation{Barrier: "ready"}, nil
}
func (a *control) Step(_ context.Context, act Action) (Observation, error) {
	a.calls++
	id := a.run
	o := Observation{Barrier: "started", Plan: Plan{Run: id}, Snapshot: Snapshot{Lanes: []Lane{{ID: "lane", Found: true, Owner: &id}}}}
	if act.Op == "observe" {
		o.Barrier = "observed"
		o.Events = []Event{{a.seq, "claim", "run", id}, {a.seq + 1, "release", "run", id}}
		if a.change != nil {
			a.change(&o)
		}
	}
	return o, nil
}

func TestReplayExactTrace(t *testing.T) {
	replay := func(a *control) Result { return Replay(t.Context(), fixedCase(), a, enabled, leaseCheck) }
	first := replay(&control{run: "first", seq: 3})
	for _, tc := range []struct {
		name, field string
		change      func(*Observation)
	}{
		{"fresh-identities", "", nil},
		{"swap", "Kind", func(o *Observation) { o.Events[0], o.Events[1] = o.Events[1], o.Events[0] }},
		{"repeat", "Kind", func(o *Observation) { o.Events[1] = o.Events[0] }},
		{"run-reference", "Object", func(o *Observation) { o.Events[1].Object = "successor" }},
		{"lease", "Lanes", func(o *Observation) { o.Lanes = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			second := replay(&control{run: "second", seq: 40, change: tc.change})
			if tc.name == "lease" && (second.Outcome != "unverified" || second.Code != "lease" || second.Turn != 2) {
				t.Fatalf("missing witness: %+v", second)
			}
			got := Compare(first, second, nil)
			if tc.field == "" {
				if got.Outcome != "pass" || len(got.Turns) != 2 || got.Turns[1].Events[0].Seq != 3 {
					t.Fatalf("lost raw trace: %+v", got)
				}
				return
			}
			if got.Outcome != "unverified" || got.Code != "divergence" || got.Turn != 2 || !strings.Contains(got.Reason, tc.field) {
				t.Fatalf("wanted %s mismatch at turn 2: %+v", tc.field, got)
			}
			t.Logf("%s turn %d: %s", got.Code, got.Turn, got.Reason)
		})
	}
}

func TestReplayDisabled(t *testing.T) {
	for _, act := range []Action{{Actor: "a", Op: "observe", Arg: "lane", Round: 1}, {Actor: "b", Op: "start", Arg: "lane", Round: 1}, {Actor: "b", Op: "observe", Arg: "other", Round: 1}, {Actor: "b", Op: "observe", Arg: "lane"}} {
		c := fixedCase()
		c.Actions[1] = act
		a := &control{}
		got := Replay(t.Context(), c, a, enabled, leaseCheck)
		if got.Outcome != "driver" || got.Code != "disabled" || got.Turn != 2 || len(got.Turns) != 1 || a.calls != 1 {
			t.Fatalf("executed disabled action: %+v", got)
		}
		t.Logf("%s turn %d: %s", got.Code, got.Turn, got.Reason)
	}
}

func TestReplayFirstFailure(t *testing.T) {
	for _, at := range []int{1, 2} {
		replay := func(reason string) Result {
			return Replay(t.Context(), fixedCase(), &control{}, enabled, func(c Case, turns []Turn) []Finding {
				if len(turns) == at {
					return []Finding{{"lease", "safety", reason}}
				}
				return leaseCheck(c, turns)
			})
		}
		first := replay("wrong owner")
		if got := Compare(first, replay("wrong owner"), nil); got.Outcome != "safety" || got.Turn != at || len(got.Turns) != at || got.Code != "lease" {
			t.Fatalf("failed replay was not preserved: %+v", got)
		}
		if got := Compare(first, replay("stale release"), nil); got.Code != "divergence" || got.Turn != at || !strings.Contains(got.Reason, "Reason") {
			t.Fatalf("different failure: %+v", got)
		}
	}
}

type blocked struct {
	control
	reached chan struct{}
}

func (b *blocked) Step(ctx context.Context, _ Action) (Observation, error) {
	close(b.reached)
	<-ctx.Done()
	return Observation{}, ctx.Err()
}
func TestReplayAbortAtBarrier(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	b := &blocked{reached: make(chan struct{})}
	done := make(chan Result, 1)
	go func() { done <- Replay(ctx, fixedCase(), b, enabled, leaseCheck) }()
	select {
	case <-b.reached:
		cancel()
	case <-ctx.Done():
		t.Fatal("barrier not reached")
	}
	select {
	case got := <-done:
		if got.Outcome != "driver" || got.Turn != 1 || got.Reason != context.Canceled.Error() {
			t.Fatalf("abort: %+v", got)
		}
	case <-time.After(time.Minute):
		t.Fatal("driver did not join")
	}
}

func TestCursorCapture(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fixture.sqlite3")
	db, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Seed(ctx, []byte(`{"kind":"fixture.seed","payload":{"records":[]}}`)); err != nil {
		t.Fatal(err)
	}
	var cursor Cursor
	failure := errors.New("incomplete snapshot")
	capture := func(fail error) (Snapshot, error) {
		return cursor.Capture(ctx, path, nil, nil, func(event.Event) bool { return false }, func(*store.Reader, []event.Event) error { return fail })
	}
	if _, err := capture(failure); !errors.Is(err, failure) || cursor != 0 {
		t.Fatalf("failed read advanced cursor: %d / %v", cursor, err)
	}
	if s, err := capture(nil); err != nil || cursor != 1 || len(s.Events) != 0 {
		t.Fatalf("ignored event: %d %+v / %v", cursor, s, err)
	}
}

func TestReplayRequiresEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Case)
		code   string
		turn   int
	}{
		{"schema", func(c *Case) { c.Schema++ }, "version", 0},
		{"fixture", func(c *Case) { c.FixtureVersion++ }, "version", 0},
		{"missing-check", func(c *Case) { c.Checks = append(c.Checks, "other") }, "other", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := fixedCase()
			tc.change(&c)
			a := &control{}
			got := Replay(t.Context(), c, a, enabled, leaseCheck)
			if got.Outcome != "unverified" || got.Code != tc.code || got.Turn != tc.turn || a.calls != tc.turn {
				t.Fatalf("incomplete evidence: %+v", got)
			}
		})
	}
}
