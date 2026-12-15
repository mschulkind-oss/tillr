package dst

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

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
		{"swap", "Kind", func(o *Observation) { o.Events[0].Kind, o.Events[1].Kind = o.Events[1].Kind, o.Events[0].Kind }},
		{"repeat", "Kind", func(o *Observation) { o.Events[1].Kind = o.Events[0].Kind }},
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
			return Replay(t.Context(), fixedCase(), &control{seq: 1}, enabled, func(c Case, turns []Turn) []Finding {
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
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	b := &blocked{reached: make(chan struct{})}
	go func() {
		select {
		case <-b.reached:
			cancel()
		case <-ctx.Done():
		}
	}()
	got := Replay(ctx, fixedCase(), b, enabled, leaseCheck)
	if got.Outcome != "driver" || got.Turn != 1 || got.Reason != context.Canceled.Error() {
		t.Fatalf("abort: %+v", got)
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

func replayArchive(t *testing.T) (Case, *Artifact) {
	t.Helper()
	c, err := ResolveCase(artifactCase())
	if err != nil {
		t.Fatal(err)
	}
	archive, err := NewArtifact(t.TempDir(), c, Manifest{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, archive
}

func TestReplayAgainstStopsAtFirstDivergence(t *testing.T) {
	for _, tc := range []struct {
		name             string
		turn             int
		repaired, safety bool
	}{
		{"setup", 0, false, false},
		{"first turn", 1, false, false},
		{"repaired", 1, true, false},
		{"fresh violation", 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, archive := replayArchive(t)
			first := Replay(t.Context(), c, &control{run: "original", seq: 7}, enabled, leaseCheck)
			if tc.turn == 0 {
				first.Setup.LogicalTime = "earlier"
			} else {
				first.Turns[0].LogicalTime = "earlier"
			}
			strict := &first
			calls := tc.turn
			if tc.repaired {
				strict = nil
				calls = len(c.Actions)
			}
			check := leaseCheck
			if tc.safety {
				check = func(Case, []Turn) []Finding { return []Finding{{"lease", "safety", "wrong owner"}} }
			}
			a := &control{run: "fresh", seq: 12}
			fresh, err := ReplayAgainst(t.Context(), c, a, enabled, check, archive, strict, nil)
			if err != nil || a.calls != calls || len(fresh.Turns) != calls || archive.next != calls+1 {
				t.Fatalf("steps=%d recorded=%d fresh=%+v err=%v", a.calls, archive.next, fresh, err)
			}
			comparison := Compare(first, fresh, nil)
			if comparison.Code != "divergence" || comparison.Turn != tc.turn || !strings.Contains(comparison.Reason, "LogicalTime") {
				t.Fatalf("lost first difference: %+v", comparison)
			}
			switch {
			case tc.safety:
				_, saved, err := LoadArtifact(filepath.Join(archive.Dir, "case.json"), nil)
				if err != nil || saved.Outcome != "safety" || saved.Code != "lease" {
					t.Fatalf("lost violation: %+v / %v", saved, err)
				}
			case tc.repaired:
				if fresh.Outcome != "pass" {
					t.Fatalf("repair: %+v", fresh)
				}
			default:
				if fresh.Outcome != "unverified" || fresh.Code != "divergence" || fresh.Reason != comparison.Reason || fresh.Turn != tc.turn {
					t.Fatalf("strict replay: %+v", fresh)
				}
			}
		})
	}
}

func TestReplayWithArtifactRoundTrip(t *testing.T) {
	for _, outcome := range []string{"pass", "safety"} {
		t.Run(outcome, func(t *testing.T) {
			c, archive := replayArchive(t)
			check := leaseCheck
			if outcome == "safety" {
				check = func(Case, []Turn) []Finding { return []Finding{{"lease", "safety", "wrong owner"}} }
			}
			run := func() *control { return &control{run: "owner", seq: 15} }
			want := Replay(t.Context(), c, run(), enabled, check)
			got, err := ReplayWithArtifact(t.Context(), c, run(), enabled, check, archive)
			if err != nil || got.Outcome != outcome || !reflect.DeepEqual(got, want) {
				t.Fatalf("archive changed execution: %+v / %v", got, err)
			}
			_, saved, err := LoadArtifact(filepath.Join(archive.Dir, "case.json"), nil)
			if err != nil || !reflect.DeepEqual(saved, got) {
				t.Fatalf("saved execution: %+v / %v", saved, err)
			}
		})
	}
}

type archiveAdapter struct {
	control
	started                 bool
	startErr                error
	beforeStart, beforeStep func()
}

func (a *archiveAdapter) Start(context.Context) (Observation, error) {
	a.started = true
	if a.beforeStart != nil {
		a.beforeStart()
	}
	return Observation{Barrier: "ready"}, a.startErr
}
func (a *archiveAdapter) Step(ctx context.Context, act Action) (Observation, error) {
	if a.beforeStep != nil {
		a.beforeStep()
	}
	return a.control.Step(ctx, act)
}

func TestReplayWithArtifactCaseBinding(t *testing.T) {
	for _, name := range []string{"different case", "stale ID", "used archive"} {
		t.Run(name, func(t *testing.T) {
			c, archive := replayArchive(t)
			switch name {
			case "different case":
				other := artifactCase()
				other.Inputs[0] = "resume"
				var err error
				c, err = ResolveCase(other)
				if err != nil {
					t.Fatal(err)
				}
			case "stale ID":
				c.Scope = "changed"
			case "used archive":
				if err := archive.Record(Turn{Observation: Observation{Barrier: "prior"}}); err != nil {
					t.Fatal(err)
				}
			}
			a := &archiveAdapter{}
			got, err := ReplayWithArtifact(t.Context(), c, a, enabled, leaseCheck, archive)
			if err == nil || a.started || got.Outcome != "driver" {
				t.Fatalf("accepted archive mismatch: %+v / %v", got, err)
			}
		})
	}
}

func incompleteReplay(t *testing.T, a *Artifact) verdict {
	t.Helper()
	var v verdict
	if err := json.Unmarshal(artifactBytes(t, a.Dir, "result.json"), &v); err != nil {
		t.Fatal(err)
	}
	if !v.Incomplete {
		t.Fatalf("missing incomplete marker: %+v", v)
	}
	if _, _, err := LoadArtifact(filepath.Join(a.Dir, "case.json"), nil); err == nil {
		t.Fatal("incomplete result became replayable")
	}
	return v
}

func TestReplayWithArtifactIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, code string
		turn, calls         int
	}{
		{"setup error", "setup", "start", 0, 0},
		{"cancelled before setup", "driver", "context", 0, 0},
		{"disabled", "driver", "disabled", 1, 0},
		{"missing check", "unverified", "lease", 1, 1},
		{"missing barrier", "unverified", "barrier", 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, archive := replayArchive(t)
			a := &archiveAdapter{control: control{seq: 10}}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			allow, check := enabled, leaseCheck
			switch tc.name {
			case "setup error":
				a.startErr = errors.New("could not start")
			case "cancelled before setup":
				cancel()
			case "disabled":
				allow = func(Observation) []Action { return nil }
			case "missing check":
				check = func(Case, []Turn) []Finding { return nil }
			case "missing barrier":
				a.change = func(o *Observation) { o.Barrier = "" }
			}
			got, err := ReplayWithArtifact(ctx, c, a, allow, check, archive)
			if err != nil || got.Outcome != tc.outcome || got.Code != tc.code || got.Turn != tc.turn || a.calls != tc.calls {
				t.Fatalf("unexpected result: %+v / %v", got, err)
			}
			v := incompleteReplay(t, archive)
			if v.Outcome != got.Outcome || v.Code != got.Code || v.Reason != got.Reason || v.Turn != got.Turn {
				t.Fatalf("lost interruption: %+v", v)
			}
			if tc.name == "disabled" && strings.Contains(string(artifactBytes(t, archive.Dir, "raw.jsonl")), `"Op":"start"`) {
				t.Fatal("disabled action recorded as attempted")
			}
		})
	}
}

func TestReplayWithArtifactInterruptedStep(t *testing.T) {
	c, archive := replayArchive(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := &blocked{reached: make(chan struct{})}
	done := make(chan struct{})
	var got Result
	var err error
	go func() { defer close(done); got, err = ReplayWithArtifact(ctx, c, a, enabled, leaseCheck, archive) }()
	select {
	case <-a.reached:
	case <-done:
		t.Fatalf("returned before reaching barrier: %+v / %v", got, err)
	case <-ctx.Done():
		t.Fatal("did not reach barrier")
	}
	// Read while the effect is blocked. A post-hoc dump cannot satisfy this.
	raw, readErr := os.ReadFile(filepath.Join(archive.Dir, "raw.jsonl"))
	cancel()
	<-done
	if readErr != nil || !strings.Contains(string(raw), `"Barrier":"ready"`) || !strings.Contains(string(raw), `"Op":"start"`) {
		t.Fatalf("lost setup or attempt: %s / %v", raw, readErr)
	}
	if err != nil || got.Outcome != "driver" || got.Code != "step" || got.Reason != context.Canceled.Error() || got.Turn != 1 || len(got.Turns) != 1 {
		t.Fatalf("interrupted step: %+v / %v", got, err)
	}
	if v := incompleteReplay(t, archive); v.Reason != context.Canceled.Error() || v.Turn != 1 {
		t.Fatalf("lost interruption: %+v", v)
	}
}

func TestReplayWithArtifactArchiveError(t *testing.T) {
	for _, fault := range []string{"attempt", "record", "finish", "finish after pass"} {
		t.Run(fault, func(t *testing.T) {
			c, archive := replayArchive(t)
			a := &archiveAdapter{control: control{seq: 10}}
			allow := enabled
			switch fault {
			case "attempt":
				allow = func(o Observation) []Action {
					if err := os.Remove(filepath.Join(archive.Dir, "raw.jsonl")); err != nil {
						t.Fatal(err)
					}
					return enabled(o)
				}
			case "record":
				a.beforeStep = func() {
					if err := os.Remove(filepath.Join(archive.Dir, "trace.jsonl")); err != nil {
						t.Fatal(err)
					}
				}
			case "finish", "finish after pass":
				if err := os.WriteFile(filepath.Join(archive.Dir, "result.json"), []byte("prior"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			check := func(Case, []Turn) []Finding { return []Finding{{"lease", "safety", "wrong owner"}} }
			if fault == "finish after pass" {
				check = leaseCheck
			}
			got, err := ReplayWithArtifact(t.Context(), c, a, allow, check, archive)
			if err == nil {
				t.Fatal("lost archive error")
			}
			if fault == "finish after pass" {
				if a.calls != 2 || got.Outcome != "driver" || got.Code != "archive" || !errors.Is(err, os.ErrExist) {
					t.Fatalf("reported pass despite failed verdict: %+v / %v", got, err)
				}
				return
			}
			if fault == "attempt" {
				if a.calls != 0 || got.Outcome != "driver" || got.Code != "archive" {
					t.Fatalf("executed without attempt: %+v", got)
				}
				return
			}
			if a.calls != 1 || got.Outcome != "safety" || got.Code != "lease" || got.Reason != "wrong owner" || got.Turn != 1 {
				t.Fatalf("lost original failure: %+v / %v", got, err)
			}
			if fault == "record" {
				if v := incompleteReplay(t, archive); v.Outcome != "safety" || v.Turn != 1 || v.ArchiveError == "" {
					t.Fatalf("lost archived finding: %+v", v)
				}
			}
		})
	}
}

func TestReplayWithArtifactHelperAbort(t *testing.T) {
	for _, where := range []string{"start", "step", "check"} {
		t.Run(where, func(t *testing.T) {
			c, archive := replayArchive(t)
			a := &archiveAdapter{}
			check := leaseCheck
			wantTurn := 1
			switch where {
			case "start":
				a.beforeStart = runtime.Goexit
				wantTurn = 0
			case "step":
				a.beforeStep = runtime.Goexit
			case "check":
				check = func(Case, []Turn) []Finding { runtime.Goexit(); return nil }
			}
			done := make(chan struct{})
			go func() { defer close(done); ReplayWithArtifact(t.Context(), c, a, enabled, check, archive) }()
			<-done
			v := incompleteReplay(t, archive)
			if v.Turn != wantTurn || v.Outcome != "driver" || v.Code != "interrupted" || v.ArchiveError != "" {
				t.Fatalf("misclassified helper abort: %+v", v)
			}
			if where != "start" {
				raw := string(artifactBytes(t, archive.Dir, "raw.jsonl"))
				if !strings.Contains(raw, `"Op":"start"`) || where == "step" && strings.Count(raw, "\n") != 2 {
					t.Fatalf("lost attempted action or invented observation: %s", raw)
				}
			}
		})
	}
}

func TestCompareRawSequence(t *testing.T) {
	replay := func(first, second int64) Result {
		a := &control{run: "owner", seq: first, change: func(o *Observation) { o.Events[1].Seq = second }}
		r := Replay(t.Context(), fixedCase(), a, enabled, leaseCheck)
		r.Setup.Events = []Event{{Seq: 2, Kind: "ready"}}
		r.Turns[0].Events = []Event{{Seq: 8, Kind: "started"}}
		return r
	}
	valid := replay(11, 12)
	for _, tc := range []struct {
		name          string
		first, second int64
	}{
		{"duplicate", 11, 11},
		{"decreasing", 11, 10},
		{"cross-turn duplicate", 8, 12},
		{"cross-turn decrease", 7, 12},
		{"gaps", 18, 42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := replay(tc.first, tc.second)
			if valid.Outcome != "pass" || other.Outcome != "pass" {
				t.Fatal("lease control failed before comparison")
			}
			for _, got := range []Result{Compare(valid, other, nil), Compare(other, valid, nil)} {
				if tc.name == "gaps" {
					if got.Outcome != "pass" {
						t.Fatalf("rejected legal gaps: %+v", got)
					}
					continue
				}
				if got.Outcome != "unverified" || got.Code != "divergence" || got.Turn != 2 || !strings.Contains(got.Reason, "event sequence") {
					t.Fatalf("missed chronology error: %s/%s turn %d: %s", got.Outcome, got.Code, got.Turn, got.Reason)
				}
			}
		})
	}
}
