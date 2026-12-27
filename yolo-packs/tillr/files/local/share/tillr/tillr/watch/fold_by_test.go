package watch

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// foldRuleDoc is a predicate rule that groups by item and reason and folds by cause (D-TW-FBC1).
const foldRuleDoc = `[[rule]]
id = "fold-fault"
scope = "*"
severity = "warning"
[rule.reads]
events = ["watch-test.fold-fault", "watch-test.fold-clear"]
[rule.when]
group_by = ["item_id", "reason"]
fold_by = ["cause"]
pattern = "predicate_match"
match = 'event.kind == "watch-test.fold-fault"'
clear_when = 'event.kind == "watch-test.fold-clear"'
window = "1h"
[rule.guidance]
summary = "fault on {{event.item_id}}"
check = ["check"]
do = ["do"]
[rule.delivery]
remediation = "escalate"
receiver = "foreground"
`

// foldRun drives one evaluator path (store-backed or in-memory source) through the same events.
type foldRun struct {
	t   *testing.T
	ev  *Evaluator
	add func(kind string, at time.Time, payload map[string]any)
}

func (f foldRun) eval(at time.Time) {
	f.t.Helper()
	f.ev.Clock = func() time.Time { return at }
	if _, err := f.ev.EvaluateRules(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f foldRun) status(at time.Time) []AlertStatus {
	f.t.Helper()
	f.ev.Clock = func() time.Time { return at }
	st, err := f.ev.ReadStatus(context.Background(), func(string) (bool, error) { return false, nil })
	if err != nil {
		f.t.Fatal(err)
	}
	return st.Alerts
}

func (f foldRun) openIDs(at time.Time) []string {
	f.t.Helper()
	var ids []string
	for _, a := range f.status(at) {
		if a.State == "open" {
			ids = append(ids, a.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func (f foldRun) fault(item, cause string, at time.Time) {
	f.add("watch-test.fold-fault", at, map[string]any{"item_id": item, "reason": "decision-collision", "cause": cause})
}

func (f foldRun) clear(item string, at time.Time) {
	f.add("watch-test.fold-clear", at, map[string]any{"item_id": item, "reason": "decision-collision"})
}

// foldPaths runs body once per evaluator path: the store-backed reconciliation and the
// in-memory source reconciliation.
func foldPaths(t *testing.T, base time.Time, body func(t *testing.T, f foldRun)) {
	t.Helper()
	// The first evaluation sets the baseline, so it runs before any event is appended.
	baseline := func(f foldRun) {
		f.eval(base.Add(-time.Minute))
		body(t, f)
	}
	registerTestKind(t, "watch-test.fold-fault")
	registerTestKind(t, "watch-test.fold-clear")
	doc := foldRuleDoc
	t.Run("store-backed", func(t *testing.T) {
		s := watchStore(t)
		ev := &Evaluator{Store: s, Rules: watchRules(t, doc)}
		baseline(foldRun{t: t, ev: ev, add: func(kind string, at time.Time, payload map[string]any) {
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Append(event.Event{Kind: kind, ObjectType: "run", Payload: raw, At: at})
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}})
	})
	t.Run("source-backed", func(t *testing.T) {
		src := &memoryObservationSource{}
		ev := &Evaluator{Source: src, Rules: watchRules(t, doc)}
		baseline(foldRun{t: t, ev: ev, add: func(kind string, at time.Time, payload map[string]any) {
			src.append(kind, at, payload)
		}})
	})
}

// Two items with one cause share one episode, two causes give two, and an empty cause keeps
// its own episode. Clearing one item keeps the shared episode open while the other holds, and
// clearing both resolves it.
func TestFoldCauseSharesEpisodeByCause(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	foldPaths(t, base, func(t *testing.T, f foldRun) {
		f.fault("item-a", "C1", base)
		f.fault("item-b", "C1", base)
		f.fault("item-c", "C2", base)
		f.eval(base)
		if got := f.openIDs(base); len(got) != 2 {
			t.Fatalf("one shared cause and one other: open episodes = %d, want 2 (%v)", len(got), got)
		}

		f.fault("item-d", "", base.Add(time.Minute))
		f.fault("item-e", "", base.Add(time.Minute))
		f.eval(base.Add(time.Minute))
		if got := f.openIDs(base.Add(time.Minute)); len(got) != 4 {
			t.Fatalf("empty causes must keep their own episodes: open = %d, want 4 (%v)", len(got), got)
		}

		f.clear("item-a", base.Add(2*time.Minute))
		f.eval(base.Add(2 * time.Minute))
		if got := f.openIDs(base.Add(2 * time.Minute)); len(got) != 4 {
			t.Fatalf("one item of the shared cause cleared while the other holds: open = %d, want 4", len(got))
		}

		f.clear("item-b", base.Add(3*time.Minute))
		f.eval(base.Add(3 * time.Minute))
		if got := f.openIDs(base.Add(3 * time.Minute)); len(got) != 3 {
			t.Fatalf("no member of the shared cause holds: open = %d, want 3", len(got))
		}

		for _, item := range []string{"item-c", "item-d", "item-e"} {
			f.clear(item, base.Add(4*time.Minute))
		}
		f.eval(base.Add(4 * time.Minute))
		if got := f.openIDs(base.Add(4 * time.Minute)); len(got) != 0 {
			t.Fatalf("nothing holds: open = %d, want 0", len(got))
		}
	})
}

// A settled episode reopens when a new item joins with the same cause.
func TestFoldCauseReopensSettledEpisode(t *testing.T) {
	base := time.Date(2026, 12, 20, 13, 0, 0, 0, time.UTC)
	foldPaths(t, base, func(t *testing.T, f foldRun) {
		f.fault("item-a", "C1", base)
		f.fault("item-b", "C1", base)
		f.eval(base)
		first := f.openIDs(base)
		if len(first) != 1 {
			t.Fatalf("shared cause: open = %d, want 1", len(first))
		}
		if err := f.ev.Investigate(context.Background(), first[0], "op", "shared cause", "ev"); err != nil {
			t.Fatal(err)
		}
		if err := f.ev.Settle(context.Background(), first[0], SettleOptions{By: "op", Outcome: OutcomeExternalFix, Ref: "pr#1", Reason: "fixed"}); err != nil {
			t.Fatal(err)
		}

		f.fault("item-c", "C1", base.Add(time.Minute))
		f.eval(base.Add(time.Minute))
		got := f.openIDs(base.Add(time.Minute))
		if !slices.Equal(got, first) {
			t.Fatalf("new item with the settled cause: open = %v, want the settled episode %v reopened", got, first)
		}
	})
}

// Lint refuses fold_by on a global group_by and accepts it on a subject group_by.
func TestFoldByLintRequiresSubjectGroup(t *testing.T) {
	registerLintTestKinds(t)
	cases := []struct {
		name, groupBy string
		wantFinding   bool
	}{
		{"global group refused", `group_by = "global"`, true},
		{"item group accepted", `group_by = "item_id"`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeLintFile(t, root, "config/tillr/backend-policy.json", minimalPolicyJSON)
			writeLintFile(t, root, "config/tillr/workflows/simple-build@v1.json", minimalLandingWorkflowJSON)
			rule := strings.Replace(minimalRuleTOML, `group_by = "item_id"`, tc.groupBy+"\nfold_by = [\"cause\"]", 1)
			writeLintFile(t, root, "config/tillr/watch/refusals.toml", rule)
			findings, err := Lint(context.Background(), LintOptions{Root: root})
			if err != nil {
				t.Fatalf("Lint: %v", err)
			}
			got := false
			for _, f := range findings {
				if strings.Contains(f.Detail, "when.fold_by") {
					got = true
				}
			}
			if got != tc.wantFinding {
				t.Fatalf("fold_by finding = %v, want %v (findings %v)", got, tc.wantFinding, findings)
			}
		})
	}
}
