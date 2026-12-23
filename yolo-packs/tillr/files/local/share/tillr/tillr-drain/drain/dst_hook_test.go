package drain_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/dst"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const hookMoveAnswer = `echo '{"state":"confirmed","reason":"evidence checked","resolves_via":"doc:evidence.md"}'`

// hookMoveCase is the fixed schedule: interrupt after the committed move, then
// restart the same store. Nothing here depends on Git.
func hookMoveCase() dst.Case {
	return dst.Case{
		Schema: 1, FixtureVersion: 1, ID: "hook-move-restart", Scenario: "hook", Scope: "controlled-non-git",
		Inputs: []string{"confirmed-answer", "finding", "lane-1"}, Actors: []string{"loop"}, Faults: []string{},
		Checks: []string{"hook.move", "hook.restart", "hook.receipt", "hook.completion", "hook.called", "hook.examined", "hook.lease", "hook.progress"},
		Goals:  []dst.Goal{{Item: "finding", State: "confirmed"}}, MaxSteps: 2, RecoveryRounds: 1,
		Actions: []dst.Action{{Actor: "loop", Op: "run-to-move"}, {Actor: "loop", Op: "restart", Round: 1}},
	}
}

// hookMoveFacts is the copied evidence at one barrier. Run is an identity and
// is aliased before the two executions are compared.
type hookMoveFacts struct {
	Witnessed    bool                `json:"witnessed"`
	LoopErr      string              `json:"loop_err"`
	Run          string              `json:"run"`
	Item         string              `json:"item"`
	State        string              `json:"state"`
	Reason       string              `json:"reason"`
	By           string              `json:"by"`
	Pointer      string              `json:"pointer"`
	Confirmed    int                 `json:"confirmed"`
	Calls        int                 `json:"calls"`
	Examined     int                 `json:"examined"`
	Candidates   int                 `json:"candidates"`
	ExaminedRuns []string            `json:"examined_runs"`
	Held         dst.Lane            `json:"held"`
	Released     dst.Lane            `json:"released"`
	Offered      []string            `json:"offered,omitempty"`
	Served       []string            `json:"served,omitempty"`
	CanAct       map[string][]string `json:"can_act,omitempty"`
}

// hookWitness is written only by the wrapper after the move is committed.
type hookWitness struct {
	done      bool
	item, run string
	lane      dst.Lane
}

// recordingHookMove stops after the real CompleteItem commits the move.
type recordingHookMove struct {
	*drain.ProcessSteps
	w *hookWitness
}

func (s recordingHookMove) CompleteItem(ctx context.Context, itemID, runID, artifactDir string, d definition.Definition) (bool, error) {
	done, err := s.ProcessSteps.CompleteItem(ctx, itemID, runID, artifactDir, d)
	if err != nil || !done {
		return done, err
	}
	db, err := store.OpenRead(ctx, s.ProcessSteps.Store)
	if err != nil {
		return done, err
	}
	lane := dst.Lane{ID: "lane-1"}
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		lane.Retention, lane.Epoch, lane.Owner, lane.Until, lane.Found, err = run.ReadLaneEpoch(r, lane.ID)
		return err
	})
	db.Close()
	if err != nil {
		return done, err
	}
	*s.w = hookWitness{done: true, item: itemID, run: runID, lane: lane}
	return done, context.Canceled
}

type hookMoveAdapter struct {
	f            loopFixture
	steps        *drain.ProcessSteps
	stager       *drain.LaneStager
	witness      hookWitness
	cursor       dst.Cursor
	examinedRuns []string
	examined     int
	candidates   int
}

func (a *hookMoveAdapter) loop(s drain.Steps) (*drain.Loop, error) {
	return drain.NewLoop(drain.LoopConfig{Root: a.f.root, Store: a.f.store, LaneRoot: a.f.laneRoot, Lanes: []string{"lane-1"}, Policy: a.f.policy, Steps: s, Stage: a.stager, Now: a.steps.Now, Report: os.Stderr, ExitWhenDrained: true, BackoffBase: time.Millisecond, NoNotify: true})
}

func (a *hookMoveAdapter) Start(context.Context) (dst.Observation, error) {
	return dst.Observation{Barrier: "setup"}, nil
}

func (a *hookMoveAdapter) Step(ctx context.Context, act dst.Action) (dst.Observation, error) {
	switch act.Op {
	case "run-to-move":
		l, err := a.loop(recordingHookMove{a.steps, &a.witness})
		if err != nil {
			return dst.Observation{}, err
		}
		_, runErr := l.Run(ctx)
		return a.observe(ctx, "moved", runErr)
	case "restart":
		l, err := a.loop(a.steps)
		if err != nil {
			return dst.Observation{}, err
		}
		_, runErr := l.Run(ctx)
		return a.observe(ctx, "drained", runErr)
	}
	return dst.Observation{}, fmt.Errorf("unknown hook operation %q", act.Op)
}

// observe copies one consistent cut. Snapshot events are the delta since the
// previous turn, so the counts below accumulate across turns.
func (a *hookMoveAdapter) observe(ctx context.Context, barrier string, runErr error) (dst.Observation, error) {
	var b hookMoveFacts
	b.Witnessed = a.witness.done
	b.Run, b.Item, b.Held = a.witness.run, a.witness.item, a.witness.lane
	if runErr != nil {
		b.LoopErr = runErr.Error()
	}
	selected := func(e event.Event) bool {
		return e.Kind == "item.update" || e.Kind == "drain.examined" || e.Kind == "drain.candidate-ready"
	}
	snap, err := a.cursor.Capture(ctx, a.f.store, []string{"finding"}, []string{"lane-1"}, selected, func(r *store.Reader, _ []event.Event) error {
		if err := r.QueryRow(`SELECT COALESCE(lifecycle_reason,''), COALESCE(lifecycle_by,''), COALESCE(resolves_via,'') FROM items WHERE item_id='finding'`).Scan(&b.Reason, &b.By, &b.Pointer); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.update' AND json_extract(payload,'$.state')='confirmed'`).Scan(&b.Confirmed); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return dst.Observation{}, err
	}
	b.State = snap.Items[0].State
	b.Released = snap.Lanes[0]
	for _, e := range snap.Events {
		switch e.Kind {
		case "drain.examined":
			a.examined++
			if e.ObjectType == "run" && e.Object == a.witness.run {
				a.examinedRuns = append(a.examinedRuns, e.Object)
			}
		case "drain.candidate-ready":
			a.candidates++
		}
	}
	b.Examined, b.ExaminedRuns, b.Candidates = a.examined, slices.Clone(a.examinedRuns), a.candidates
	if barrier == "drained" {
		b.Offered, b.Served = []string{"loop"}, []string{"loop"}
		b.CanAct = map[string][]string{"finding": {"loop"}}
	}
	calls, err := os.ReadFile(a.f.count)
	if err != nil && !os.IsNotExist(err) {
		return dst.Observation{}, err
	}
	b.Calls = strings.Count(string(calls), "called")
	raw, err := json.Marshal(b)
	if err != nil {
		return dst.Observation{}, err
	}
	return dst.Observation{Barrier: barrier, Snapshot: snap, Facts: raw}, nil
}

func hookMoveEnabled(o dst.Observation) []dst.Action {
	switch o.Barrier {
	case "setup":
		return []dst.Action{{Actor: "loop", Op: "run-to-move"}}
	case "moved":
		return []dst.Action{{Actor: "loop", Op: "restart", Round: 1}}
	case "drained":
		return []dst.Action{}
	}
	return nil
}

// hookMoveViolation names the first broken fact for one check, or "" when it holds.
func hookMoveViolation(name string, barrier string, b hookMoveFacts) string {
	switch name {
	case "hook.move":
		if barrier == "moved" && (!b.Witnessed || b.LoopErr != context.Canceled.Error() || b.Item != "finding" || b.Run == "") {
			return fmt.Sprintf("stop was not the committed move: witnessed=%t item=%q run=%q loop_err=%q", b.Witnessed, b.Item, b.Run, b.LoopErr)
		}
	case "hook.restart":
		if barrier == "drained" && b.LoopErr != "" {
			return "restart returned " + b.LoopErr
		}
	case "hook.receipt":
		if b.State != "confirmed" || b.Reason != "evidence checked" || b.By != "definition:findings" || b.Pointer != "doc:evidence.md" {
			return fmt.Sprintf("receipt %s %s %s %s", b.State, b.Reason, b.By, b.Pointer)
		}
	case "hook.completion":
		if b.Confirmed != 1 {
			return fmt.Sprintf("confirmed item.update count = %d, want 1", b.Confirmed)
		}
	case "hook.called":
		if b.Calls != 1 {
			return fmt.Sprintf("hook calls = %d, want 1", b.Calls)
		}
	case "hook.examined":
		if b.Candidates != 0 {
			return fmt.Sprintf("candidate-ready = %d, want 0", b.Candidates)
		}
		if barrier == "drained" && (b.Examined != 1 || !slices.Equal(b.ExaminedRuns, []string{b.Run})) {
			return fmt.Sprintf("examined = %d runs=%q, want run %q once", b.Examined, b.ExaminedRuns, b.Run)
		}
		if barrier == "moved" && b.Examined != 0 {
			return fmt.Sprintf("examined before restart = %d, want 0", b.Examined)
		}
	case "hook.lease":
		if barrier == "moved" && (!b.Held.Found || b.Held.Retention != run.LaneRetentionLeased || b.Held.Owner == nil || *b.Held.Owner != b.Run || b.Released.State != run.LaneStateIdle || b.Released.Owner != nil) {
			return fmt.Sprintf("move did not hold lane lease: held=%+v observed=%+v run=%q", b.Held, b.Released, b.Run)
		}
		if barrier == "drained" && (!b.Released.Found || b.Released.State != run.LaneStateIdle || b.Released.Owner != nil) {
			return fmt.Sprintf("restart did not release lane lease: %+v", b.Released)
		}
	}
	return ""
}

func validateHookCase(c dst.Case) error {
	if len(c.Inputs) == 0 || c.Inputs[0] != "confirmed-answer" {
		return fmt.Errorf("unknown hook fixture %q", c.Inputs)
	}
	want := hookMoveCase()
	want.ID = c.ID
	if !reflect.DeepEqual(c, want) {
		return fmt.Errorf("unsupported hook case %s", c.ID)
	}
	return nil
}

func validateHookDiff(diff string) error {
	if diff == "" || diff == "clean" {
		return nil
	}
	if raw, err := hex.DecodeString(diff); err != nil || len(raw) != sha256.Size {
		return fmt.Errorf("expected clean or SHA-256 diff identity, got %q", diff)
	}
	return nil
}

func changedHookSource(saved, current dst.Manifest) bool {
	changed := func(before, after string) bool { return before != "" && after != "" && before != after }
	return changed(saved.Revision, current.Revision) || changed(strings.ToLower(saved.Diff), strings.ToLower(current.Diff))
}

func hookManifest(t *testing.T) dst.Manifest {
	t.Helper()
	if err := validateHookDiff(os.Getenv("TILLR_DST_DIFF")); err != nil {
		t.Fatal(err)
	}
	c, err := dst.ResolveCase(hookMoveCase())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]dst.Case{c})
	if err != nil {
		t.Fatal(err)
	}
	return dst.Manifest{
		Revision: os.Getenv("TILLR_DST_REVISION"), Diff: os.Getenv("TILLR_DST_DIFF"),
		GitVersion: "inapplicable", CorpusDigest: fmt.Sprintf("%x", sha256.Sum256(raw)),
		MaxFaults: 1, GeneratorVersion: "fixed", Input: "fixed",
	}
}

// checkHookMove judges only the last observed prefix; earlier turns were judged when they ran.
func checkHookMove(c dst.Case, turns []dst.Turn) []dst.Finding {
	last := turns[len(turns)-1]
	var b hookMoveFacts
	if err := json.Unmarshal(last.Facts, &b); err != nil {
		return []dst.Finding{{Code: "facts", Outcome: "unverified", Reason: err.Error()}}
	}
	out := make([]dst.Finding, 0, len(c.Checks))
	for _, name := range c.Checks {
		if name == "hook.progress" {
			out = append(out, hookMoveProgress(c, last, b, out))
			continue
		}
		if reason := hookMoveViolation(name, last.Barrier, b); reason != "" {
			out = append(out, dst.Finding{Code: name, Outcome: "safety", Reason: reason})
			continue
		}
		out = append(out, dst.Finding{Code: name, Outcome: "pass"})
	}
	return out
}

func hookMoveProgress(c dst.Case, turn dst.Turn, b hookMoveFacts, safety []dst.Finding) dst.Finding {
	f := dst.Finding{Code: "hook.progress", Outcome: "pass", Reason: "before recovery"}
	if turn.Action.Round == 0 {
		return f
	}
	p := dst.Progress{Round: turn.Action.Round, Bound: c.RecoveryRounds, Goals: c.Goals,
		Offered: b.Offered, Served: b.Served, CanAct: b.CanAct, Safety: safety,
		Observed: map[string]dst.ProgressItem{}}
	for _, item := range turn.Items {
		p.Observed[item.ID] = dst.ProgressItem{State: item.State, Next: hookMoveEnabled(turn.Observation)}
	}
	f.Reason = dst.CheckProgress(p)
	if f.Reason != "pass" && f.Reason != "continue" {
		f.Outcome = f.Reason
	}
	return f
}

func projectHookMove(a dst.Aliases, raw json.RawMessage) (json.RawMessage, error) {
	var b hookMoveFacts
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, err
	}
	b.Run = a.Name("run", b.Run)
	for i := range b.ExaminedRuns {
		b.ExaminedRuns[i] = a.Name("run", b.ExaminedRuns[i])
	}
	for _, lane := range []*dst.Lane{&b.Held, &b.Released} {
		if lane.Owner != nil {
			owner := a.Name("run", *lane.Owner)
			lane.Owner = &owner
		}
	}
	return json.Marshal(b)
}

func executeHookMove(t *testing.T, answer string, c dst.Case, m dst.Manifest, expected *dst.Result) (dst.Result, string) {
	t.Helper()
	if err := validateHookCase(c); err != nil {
		t.Fatal(err)
	}
	f, steps, stager := hookFixture(t, answer, true)
	a := &hookMoveAdapter{f: f, steps: steps, stager: stager}
	var archive *dst.Artifact
	var dir string
	if root := os.Getenv("TILLR_DST_OUT"); root != "" {
		var err error
		archive, err = dst.NewArtifact(root, c, m, projectHookMove)
		if err != nil {
			t.Fatalf("driver: create hook archive: %v", err)
		}
		dir = archive.Dir
		t.Logf("archive=%s", dir)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("revision=%s diff=%s case=%s", m.Revision, m.Diff, raw)
	r, err := dst.ReplayAgainst(ctx, c, a, hookMoveEnabled, checkHookMove, archive, expected, projectHookMove)
	if err != nil {
		t.Errorf("driver: archive: %v; %s/%s at turn %d: %s", err, r.Outcome, r.Code, r.Turn, r.Reason)
	}
	return r, dir
}

func compareHookMove(t *testing.T, first, fresh dst.Result, dir string) dst.Result {
	t.Helper()
	got := dst.Compare(first, fresh, projectHookMove)
	if dir != "" {
		raw, err := json.Marshal(struct {
			Outcome, Code, Reason string
			Turn                  int
		}{got.Outcome, got.Code, got.Reason, got.Turn})
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "comparison.json"), raw, 0600)
		}
		if err != nil {
			t.Errorf("driver: save comparison: %v", err)
		}
	}
	if got.Outcome != "pass" {
		raw, _ := json.Marshal([]dst.Result{first, fresh})
		t.Logf("%s turn %d: %s: %s; traces=%s", first.Case.ID, got.Turn, got.Code, got.Reason, raw)
	}
	return got
}

// replayHookMove runs two fresh executions and returns the comparison, so a
// difference in any barrier is reported before the first verdict is trusted.
func replayHookMove(t *testing.T, answer string) dst.Result {
	t.Helper()
	c, err := dst.ResolveCase(hookMoveCase())
	if err != nil {
		t.Fatal(err)
	}
	m := hookManifest(t)
	var results []dst.Result
	var dir string
	// Both executions are one proof, not independently selectable subtests.
	// A targeted -run must not filter out the replay we compare below.
	for execution := 0; execution < 2; execution++ {
		var expected *dst.Result
		if len(results) == 1 {
			expected = &results[0]
		}
		r, path := executeHookMove(t, answer, c, m, expected)
		results = append(results, r)
		dir = path
	}
	if len(results) != 2 {
		raw, _ := json.Marshal(results)
		t.Fatalf("%s: require two executions, observed %d: %s", c.ID, len(results), raw)
	}
	return compareHookMove(t, results[0], results[1], dir)
}

func TestDSTReplayHook(t *testing.T) {
	path := os.Getenv("TILLR_DST_CASE")
	if path == "" {
		t.Skip("set TILLR_DST_CASE to a saved case.json")
	}
	saved, first, err := dst.LoadArtifact(path, projectHookMove)
	if err != nil {
		t.Fatalf("unverified hook archive: %v", err)
	}
	if err := validateHookCase(first.Case); err != nil {
		t.Fatalf("unverified: %v", err)
	}
	if err := validateHookDiff(saved.Diff); err != nil {
		t.Fatalf("unverified: %v", err)
	}
	if saved.GeneratorVersion != "fixed" || saved.Input != "fixed" || saved.MaxFaults != 1 || saved.GitVersion != "inapplicable" {
		t.Fatal("unverified: unsupported hook manifest")
	}
	current := hookManifest(t)
	expected := &first
	if changedHookSource(saved, current) {
		expected = nil
	}
	fresh, dir := executeHookMove(t, hookMoveAnswer, first.Case, current, expected)
	got := compareHookMove(t, first, fresh, dir)
	if expected == nil {
		t.Logf("source changed: %s/%s to %s/%s; comparison %s/%s at turn %d: %s", saved.Revision, saved.Diff, current.Revision, current.Diff, got.Outcome, got.Code, got.Turn, got.Reason)
		got = fresh
	}
	if got.Outcome != "pass" {
		t.Fatalf("%s: %s at turn %d: %s", got.Outcome, got.Code, got.Turn, got.Reason)
	}
}

func TestHookCompletionReplayControls(t *testing.T) {
	r := replayHookMove(t, hookMoveAnswer)
	if r.Outcome != "pass" {
		t.Fatalf("baseline %s: %s at turn %d: %s", r.Outcome, r.Code, r.Turn, r.Reason)
	}
	for _, tc := range []struct {
		op, code string
		change   func(*hookMoveFacts)
	}{
		{"run-to-move", "hook.move", func(b *hookMoveFacts) { b.Witnessed = false }},
		{"run-to-move", "hook.receipt", func(b *hookMoveFacts) { b.Pointer = "doc:other.md" }},
		{"run-to-move", "hook.completion", func(b *hookMoveFacts) { b.Confirmed = 2 }},
		{"restart", "hook.restart", func(b *hookMoveFacts) { b.LoopErr = "replacement failed" }},
		{"restart", "hook.called", func(b *hookMoveFacts) { b.Calls = 2 }},
		{"restart", "hook.examined", func(b *hookMoveFacts) { b.Candidates = 1 }},
		{"restart", "hook.examined", func(b *hookMoveFacts) { b.ExaminedRuns[0] = "another-run" }},
	} {
		i := slices.IndexFunc(r.Turns, func(turn dst.Turn) bool { return turn.Action.Op == tc.op })
		if i < 0 {
			t.Fatalf("missing %s", tc.op)
		}
		prefix := slices.Clone(r.Turns[:i+1])
		var b hookMoveFacts
		if err := json.Unmarshal(prefix[i].Facts, &b); err != nil {
			t.Fatal(err)
		}
		tc.change(&b)
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		prefix[i].Facts = raw
		checks := checkHookMove(r.Case, prefix)
		n := slices.IndexFunc(checks, func(f dst.Finding) bool { return f.Outcome != "pass" })
		if n < 0 || checks[n].Code != tc.code || checks[n].Outcome != "safety" {
			t.Fatalf("%s control at turn %d: want %s, got %+v", tc.op, i+1, tc.code, checks)
		}
		t.Logf("%s control at turn %d: %s", tc.op, i+1, tc.code)
	}

	i := slices.IndexFunc(r.Turns, func(turn dst.Turn) bool { return turn.Action.Op == "restart" })
	if i < 0 {
		t.Fatal("missing restart progress turn")
	}
	for _, tc := range []struct {
		name, outcome string
		change        func(*hookMoveFacts, *dst.Turn)
	}{
		{"missing roster", "unverified", func(b *hookMoveFacts, _ *dst.Turn) { b.Offered = nil }},
		{"unserved actor", "unverified", func(b *hookMoveFacts, _ *dst.Turn) { b.Served = []string{} }},
		{"no capable mover", "progress", func(b *hookMoveFacts, turn *dst.Turn) {
			b.CanAct["finding"] = []string{}
			turn.Items[0].State = "in-queue"
		}},
		{"quiescence before goal", "progress", func(b *hookMoveFacts, turn *dst.Turn) {
			turn.Items[0].State = "in-queue"
			b.CanAct["finding"] = []string{"loop"}
		}},
	} {
		prefix := slices.Clone(r.Turns[:i+1])
		var b hookMoveFacts
		if err := json.Unmarshal(prefix[i].Facts, &b); err != nil {
			t.Fatal(err)
		}
		tc.change(&b, &prefix[i])
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		prefix[i].Facts = raw
		checks := checkHookMove(r.Case, prefix)
		n := slices.IndexFunc(checks, func(f dst.Finding) bool { return f.Code == "hook.progress" })
		if n < 0 || checks[n].Outcome != tc.outcome {
			t.Fatalf("%s: want hook.progress %s, got %+v", tc.name, tc.outcome, checks)
		}
		t.Logf("%s control at turn %d: %s", tc.name, i+1, checks[n].Outcome)
	}
}
