package splitclosing

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestSettleExtendRefusalPerCurrentRun(t *testing.T) {
	ctx := t.Context()
	for _, kind := range []string{StartedKind, RefusedKind, HeldKind} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	env := Env{Store: filepath.Join(dir, "store.db"), Now: time.Now, CountSpend: func(run.Record) {}}
	s, err := store.InitFixture(ctx, env.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exec := func(q string) {
		t.Helper()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error { _, err := tx.Exec(q); return err }); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: "parent", Title: "Parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource}},
			item.SeedItem{ItemID: item.SplitPartID("parent", "old"), Title: "Old", State: "landed"},
		)
	}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO item_splits VALUES('parent','{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}')`)
	read := func() State {
		t.Helper()
		var st State
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			st, err = ReadState(r, "parent")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	start := func(id, output string) State {
		t.Helper()
		p := StartedPayload{ItemID: "parent", RunID: id, Kind: RunKindExtend, StatementHash: read().StatementHash, OutputPath: filepath.Join(dir, id)}
		if err := os.WriteFile(p.OutputPath, []byte(output), 0600); err != nil {
			t.Fatal(err)
		}
		if err := appendStarted(ctx, env.Store, "parent", p, env.Now()); err != nil {
			t.Fatal(err)
		}
		return read()
	}
	settle := func(st State, want bool) {
		t.Helper()
		worked, err := settleExtend(ctx, env, s, "parent", st, *st.Started, RunResult{})
		if err != nil || worked != want {
			t.Errorf("settle %s: worked=%t want %t, err=%v", st.Started.RunID, worked, want, err)
		}
	}
	// A new run can submit existing parts. ExtendSplit accepts the replay,
	// but it cannot settle this run as a successful extension.
	noop := start("noop", `{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}`)
	settle(noop, true)
	if st := read(); st.Started != nil || st.Refused == nil || st.Refused.Reason != "extension added no new split parts" {
		t.Errorf("no growth: started=%+v refused=%+v", st.Started, st.Refused)
	}
	first := start("first", `{"bad_one":1}`)
	env.CheckRun = func(context.Context, string) (RunResult, RunState, error) { return RunResult{}, RunStateRunning, nil }
	if got, err := Advance(ctx, env, ""); err != nil || got != (AdvanceResult{Pending: true}) {
		t.Fatalf("running poll: %+v, %v", got, err)
	}
	// A rejected witness must roll the append back, leaving this run active.
	rejected := first
	rejected.RefusalSeq = math.MaxInt64
	if worked, err := settleExtend(ctx, env, s, "parent", rejected, *first.Started, RunResult{}); err == nil || worked || read().Started == nil {
		t.Fatalf("invalid refusal sequence: worked=%v err=%v", worked, err)
	}
	settle(first, true)
	settle(first, false)
	env.CanStart = func(context.Context) bool { return false }
	if got, err := Advance(ctx, env, ""); err != nil || got != (AdvanceResult{}) {
		t.Fatalf("capacity poll: %+v, %v", got, err)
	}
	env.CanStart = nil
	env.SelectSeats = func(string) (SeatSelection, bool) { return SeatSelection{}, false }
	if got, err := Advance(ctx, env, ""); err != nil || got != (AdvanceResult{}) {
		t.Fatalf("seat poll: %+v, %v", got, err)
	}
	second := start("second", `{"bad_two":2}`)
	settle(second, true)
	if st := read(); st.Started != nil || st.Refused == nil || st.Refused.RunID != "second" || !strings.Contains(st.Refused.Reason, "bad_two") {
		t.Fatalf("second refusal: started=%+v refused=%+v", st.Started, st.Refused)
	}
	stale := start("stale", `{"bad_three":3}`)
	current := start("current", `{"bad_two":2}`)
	settle(stale, false)
	settle(current, true)
	if st := read(); st.Held == nil || st.Held.RunID != "current" || st.Held.Mover != "operator" {
		t.Fatalf("repeat: held=%+v", st.Held)
	}
	// A newer start can win between polling the old run and writing its hold.
	start("superseded", "")
	spent := 0
	var consumed []string
	env.CountSpend = func(run.Record) { spent++ }
	env.ConsumeRun = func(id string) { consumed = append(consumed, id) }
	env.CheckRun = func(_ context.Context, id string) (RunResult, RunState, error) {
		if id == "superseded" {
			start("replacement", "")
		}
		return RunResult{Err: ErrNoTerminalRecord}, RunStateFinished, nil
	}
	if got, err := Advance(ctx, env, ""); err != nil || got.Worked || spent != 0 || len(consumed) != 1 || consumed[0] != "superseded" {
		t.Fatalf("stale hold: %+v, err=%v spent=%d consumed=%v", got, err, spent, consumed)
	}
	if got, err := Advance(ctx, env, ""); err != nil || !got.Worked || spent != 1 || len(consumed) != 2 || consumed[1] != "replacement" {
		t.Fatalf("replacement hold: %+v, err=%v spent=%d consumed=%v", got, err, spent, consumed)
	}
	if st := read(); st.Started != nil || st.Held != nil {
		t.Fatalf("replacement should be ready for recovery: %+v", st)
	}
	// Simulate recovery after the extension committed but before the loop
	// consumed the result. It must not turn into a new no-growth refusal.
	replaced := start("replaced", `{"parts":[{"label":"new","title":"New","share":"new","required":true}]}`)
	exec(`UPDATE item_splits SET statement='{"parts":[{"label":"old","title":"Old","share":"old","required":true},{"label":"new","title":"New","share":"new","required":true}]}'`)
	settle(replaced, false)
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.EventsForObjects(0, []string{"parent"}, RefusedKind)
		if err == nil && (len(events) != 4 || events[1].Seq <= events[0].Seq || events[2].Seq <= events[1].Seq || events[3].Seq <= events[2].Seq) {
			t.Errorf("refusal events: %+v", events)
		}
		if err == nil && len(events) == 4 && (!strings.Contains(string(events[2].Payload), "bad_two") || !strings.Contains(string(events[3].Payload), "bad_two")) {
			t.Errorf("repeated schema refusal did not keep its own durable event: %+v", events)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestParseOperatorHoldExtensionOutput(t *testing.T) {
	for _, raw := range []string{
		`{"operator_hold":true,"reason":"policy contradiction","summary":"operator must resolve it"}`,
		`{"owner_decision":true,"reason":"policy contradiction","summary":"operator must resolve it"}`,
	} {
		out, err := parseExtensionOutput([]byte(raw))
		if err != nil {
			t.Fatalf("parse operator hold %s: %v", raw, err)
		}
		if out.Extension != nil || out.Superseded != nil || (out.OperatorHold == nil && out.Owner == nil) {
			t.Fatalf("operator hold parsed as another outcome: %+v", out)
		}
	}
	for _, raw := range []string{
		`{"operator_hold":true}`,
		`{"operator_hold":false,"reason":"policy contradiction"}`,
		`{"owner_decision":true}`,
		`{"owner_decision":false,"reason":"policy contradiction"}`,
		`{not json`,
	} {
		if _, err := parseExtensionOutput([]byte(raw)); err == nil {
			t.Fatalf("accepted incomplete or invalid extension outcome: %s", raw)
		}
	}
}

func TestParseSupersededExtensionOutput(t *testing.T) {
	valid := `{"outcome":"superseded","reason":"newer landed contract replaced c6","superseded_criteria":["c6"],"evidence":["commit:abcdef0","doc:docs/contract.md"]}`
	out, err := parseExtensionOutput([]byte(valid))
	if err != nil || out.Superseded == nil || out.Superseded.Outcome != "superseded" || out.Extension != nil || out.Owner != nil {
		t.Fatalf("parse valid superseded output: %+v, %v", out, err)
	}
	for _, raw := range []string{
		`{"outcome":"superseded","reason":"x","superseded_criteria":["c6"],"evidence":["freeform claim"]}`,
		`{"outcome":"superseded","reason":"x","superseded_criteria":[],"evidence":["commit:abcdef0"]}`,
		`{"outcome":"superseded","reason":"x","superseded_criteria":["c6"],"evidence":["doc:docs/a.md"]}`,
		`{"outcome":"superseded","reason":"x","superseded_criteria":["c6"],"evidence":["commit:abcdef0"],"parts":[]}`,
	} {
		if _, err := parseExtensionOutput([]byte(raw)); err == nil {
			t.Fatalf("accepted invalid superseded output: %s", raw)
		}
	}
}

func TestFormatExtensionBriefCarriesRefusalHistory(t *testing.T) {
	var reasons []string
	for _, r := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r2", "r7"} {
		reasons = append(reasons, r)
	}
	brief := FormatExtensionBrief("parent", "run", "/root", "/out.json", "seats", nil, nil, nil, nil, nil,
		&FindingPayload{RunID: "check", TrunkSHA: "abc", Findings: []FindingEntry{{CriterionID: "c1", Reason: "gap"}}}, reasons)
	for _, want := range []string{"- r4\n", "- r5\n", "- r6\n", "- r2\n", "- r7\n", "### Schema Contract", "operator_hold", "tillr-shim (go/whole-suite)", "landed gate-check receipt"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief missing %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "- r1\n") || strings.Contains(brief, "- r3\n") {
		t.Errorf("brief kept a reason beyond the last %d distinct (r1 and r3 are outside it):\n%s", extensionRefusalHistoryLimit, brief)
	}
	if strings.Index(brief, "- r6\n") > strings.Index(brief, "- r2\n") {
		t.Errorf("repeated reason r2 must keep its latest position, after r6:\n%s", brief)
	}
}

func TestSplitExtendCircuitBreakerHoldsOnThirdRefusal(t *testing.T) {
	ctx := t.Context()
	for _, kind := range []string{StartedKind, RefusedKind, HeldKind} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	env := Env{Store: filepath.Join(dir, "store.db"), Now: time.Now, CountSpend: func(run.Record) {}}
	s, err := store.InitFixture(ctx, env.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: "parent", Title: "Parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource}},
			item.SeedItem{ItemID: item.SplitPartID("parent", "old"), Title: "Old", State: "landed"},
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_splits VALUES('parent','{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := func() State {
		t.Helper()
		var st State
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			st, err = ReadState(r, "parent")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	// Alternating refusals defeat a last-refusal-only repeat check, so the breaker
	// must count consecutive refusals and hold on the third.
	for i, output := range []string{`{"bad_one":1}`, `{"bad_two":2}`, `{"bad_one":1}`} {
		id := []string{"a1", "a2", "a3"}[i]
		p := StartedPayload{ItemID: "parent", RunID: id, Kind: RunKindExtend, StatementHash: read().StatementHash, OutputPath: filepath.Join(dir, id)}
		if err := os.WriteFile(p.OutputPath, []byte(output), 0600); err != nil {
			t.Fatal(err)
		}
		if err := appendStarted(ctx, env.Store, "parent", p, env.Now()); err != nil {
			t.Fatal(err)
		}
		st := read()
		worked, err := settleExtend(ctx, env, s, "parent", st, *st.Started, RunResult{})
		if err != nil || !worked {
			t.Fatalf("settle %s: worked=%t err=%v", id, worked, err)
		}
	}
	st := read()
	if st.Held == nil || st.Held.Mover != "operator" || !strings.Contains(st.Held.Reason, "3 consecutive") {
		t.Fatalf("third refusal: held=%+v, want operator hold naming the limit", st.Held)
	}
	if got := strings.Join(st.Refusals, "|"); !strings.Contains(got, "bad_one") || !strings.Contains(got, "bad_two") || len(st.Refusals) != 3 {
		t.Fatalf("cumulative refusals = %q, want all three", got)
	}
}

func TestOperatorRetryStartsFreshCircuitBreakerBudget(t *testing.T) {
	ctx := t.Context()
	for _, kind := range []string{StartedKind, RefusedKind, HeldKind} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	env := Env{Store: filepath.Join(dir, "store.db"), Now: time.Now, CountSpend: func(run.Record) {}}
	s, err := store.InitFixture(ctx, env.Store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: "parent", Title: "Parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource}},
			item.SeedItem{ItemID: item.SplitPartID("parent", "old"), Title: "Old", State: "landed"},
		)
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_splits VALUES('parent','{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := func() State {
		t.Helper()
		var st State
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			st, err = ReadState(r, "parent")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}
	settle := func(id, output string) {
		t.Helper()
		p := StartedPayload{ItemID: "parent", RunID: id, Kind: RunKindExtend, StatementHash: read().StatementHash, OutputPath: filepath.Join(dir, id)}
		if err := os.WriteFile(p.OutputPath, []byte(output), 0600); err != nil {
			t.Fatal(err)
		}
		if err := appendStarted(ctx, env.Store, "parent", p, env.Now()); err != nil {
			t.Fatal(err)
		}
		st := read()
		worked, err := settleExtend(ctx, env, s, "parent", st, *st.Started, RunResult{})
		if err != nil || !worked {
			t.Fatalf("settle %s: worked=%t err=%v", id, worked, err)
		}
	}
	for i, output := range []string{`{"bad_one":1}`, `{"bad_two":2}`, `{"bad_one":1}`} {
		settle([]string{"a1", "a2", "a3"}[i], output)
	}
	if st := read(); st.Held == nil || st.Held.RunID != "a3" {
		t.Fatalf("third refusal: held=%+v, want hold on a3", st.Held)
	}
	// The operator supersedes the held run, which releases the hold and starts a new cycle.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO retries (retry_id, item_id, supersedes_run_id, requested_by, reason, requested_at) VALUES ('r1', 'parent', 'a3', 'whale', 'retry', 1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if st := read(); st.Held != nil || st.ConsecutiveRefusals != 0 {
		t.Fatalf("after retry: held=%+v consecutive=%d, want no hold and a fresh count", st.Held, st.ConsecutiveRefusals)
	}
	// The retried run's first refusal is one refusal of a fresh budget; the earlier
	// reasons still ride in the brief.
	settle("a4", `{"bad_two":2}`)
	st := read()
	if st.Held != nil {
		t.Fatalf("first refusal of the new cycle held the parent: %+v", st.Held)
	}
	if st.ConsecutiveRefusals != 1 {
		t.Fatalf("consecutive refusals = %d after one refusal of the new cycle, want 1", st.ConsecutiveRefusals)
	}
	if len(st.Refusals) != 4 {
		t.Fatalf("cumulative refusals = %q, want all four", st.Refusals)
	}
}

// TestClosingCheckVerdictCarriesCommandResultsInReason pins the closing-check verdict
// contract the brief states: command results go in an entry's reason, and a top-level
// verification key is refused by the judge decoder, as the closing check reported.
func TestClosingCheckVerdictCarriesCommandResultsInReason(t *testing.T) {
	brief := FormatClosingBrief("parent", "closing-run", "/root", "abc", "def", "/out.json", "seats", nil, nil,
		[]Criterion{{ID: "c1", Text: "First criterion", ClaimClass: "verification", Hash: item.CriterionHash("First criterion")}},
		&item.SplitStatement{}, nil)
	if strings.Contains(brief, "record your own command") || !strings.Contains(brief, "state each command and its result in that criterion's reason") || !strings.Contains(brief, "tillr-shim (go/whole-suite)") || !strings.Contains(brief, "landed gate-check receipt") {
		t.Fatalf("closing brief does not place command results in the verdict reason:\n%s", brief)
	}
	const verdict = `{"evaluated_head":"abc","evaluated_tree":"def","outcome":"pass","verdicts":[{"criterion_id":"c1","criterion_hash":"` +
		`h","verdict":"done","claim_class":"verification","reason":"go test -run TestX ./pkg passed","evidence":["commit:abc"]}]}`
	dec := json.NewDecoder(strings.NewReader(verdict))
	dec.DisallowUnknownFields()
	var out item.JudgeOutput
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("verdict with command result in reason refused: %v", err)
	}
	dec = json.NewDecoder(strings.NewReader(`{"outcome":"pass","verification":{"command":"go test"},"verdicts":[]}`))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err == nil || !strings.Contains(err.Error(), `unknown field "verification"`) {
		t.Fatalf("top-level verification key was not refused as unknown: %v", err)
	}
}

func TestSettleCheckRejectsEditBetweenValidationAndFindingWrite(t *testing.T) {
	ctx := t.Context()
	for _, kind := range []string{StartedKind, FindingKind, HeldKind} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	storePath := filepath.Join(dir, "store.db")
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const statement = `{"parts":[{"label":"old","title":"Old","share":"old","required":true}]}`
	const criterion = "Work joins before teardown."
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if err := item.SeedItems(tx, item.SeedItem{
			ItemID: "parent", State: "blocked", WaitingOn: &item.WaitingOn{Source: item.SplitWaitSource},
			Criteria: []item.SeedCriterion{{CriterionID: "c5", Text: criterion, ClaimClass: item.ClaimVerification}},
		}); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_splits VALUES('parent',?)`, statement)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	started := StartedPayload{
		ItemID: "parent", RunID: "closing-parent-1", Kind: RunKindCheck, StatementHash: item.CriterionHash(statement),
		TrunkSHA: strings.Repeat("a", 40), TrunkTree: strings.Repeat("b", 40), OutputPath: filepath.Join(dir, "eval.output"), Route: "reviewer",
	}
	if err := WriteAtomicJSON(started.OutputPath, item.JudgeOutput{
		EvaluatedHead: started.TrunkSHA, EvaluatedTree: started.TrunkTree, Outcome: "fail",
		Verdicts: []item.JudgeEntry{{
			CriterionID: "c5", CriterionHash: item.CriterionHash(criterion), ClaimClass: item.ClaimVerification,
			Verdict: item.VerdictNotDone, Reason: "work remains at teardown", Evidence: []string{"cmd:closing-check"},
			Findings: item.VerdictFindings{{Kind: "gap", Case: "work remains", Paths: []string{"file:join_test.go"}}},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if err := appendStarted(ctx, storePath, started.ItemID, started, at); err != nil {
		t.Fatal(err)
	}
	clockCalls := 0
	env := Env{Now: func() time.Time {
		clockCalls++
		if clockCalls == 2 { // The finding timestamp is taken after CheckJudge's read transaction.
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET edit_revision=1 WHERE item_id='parent'`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		return at
	}}
	if settled, err := settleCheck(ctx, env, s, started.ItemID, started, RunResult{}); err != nil || !settled {
		t.Fatalf("settled=%v err=%v", settled, err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		st, err := ReadState(r, started.ItemID)
		if err == nil && (st.Finding != nil || st.Held == nil || !strings.Contains(st.Held.Reason, "current edit_revision is 1")) {
			t.Fatalf("finding=%+v hold=%+v, want stale hold and no finding", st.Finding, st.Held)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
