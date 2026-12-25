package originreconcile

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
)

var errTransient = errors.New("database is locked")

// fakeEffects is an in-memory git and store. fail names the effect that returns an error.
type fakeEffects struct {
	cursor     string
	rewritten  bool
	commits    []Commit
	paths      map[string][]string
	landed     []string
	inProgress []string
	snap       Snapshot
	refuse     map[string]bool // Settle finds a landing claim taken after the snapshot
	fail       string

	calls   []string
	settled map[string][]Observed
	moves   []Move
}

func (f *fakeEffects) call(name string) error {
	f.calls = append(f.calls, name)
	if f.fail == name {
		return errTransient
	}
	return nil
}

func (f *fakeEffects) Cursor(context.Context) (string, error) { return f.cursor, f.call("Cursor") }
func (f *fakeEffects) Ancestor(context.Context, string, string) (bool, error) {
	return !f.rewritten, f.call("Ancestor")
}
func (f *fakeEffects) Commits(context.Context, string, string) ([]Commit, error) {
	return slices.Clone(f.commits), f.call("Commits")
}
func (f *fakeEffects) Landings(context.Context) ([]string, []string, error) {
	return f.landed, f.inProgress, f.call("Landings")
}
func (f *fakeEffects) Snapshot(context.Context) (Snapshot, error) { return f.snap, f.call("Snapshot") }
func (f *fakeEffects) ChangedPaths(_ context.Context, sha string) ([]string, error) {
	return f.paths[sha], f.call("ChangedPaths")
}
func (f *fakeEffects) Touching(_ context.Context, _, _ string, docs []string) ([]string, error) {
	var out []string
	for _, c := range slices.Backward(f.commits) {
		if touchesAny(f.paths[c.SHA], docs) {
			out = append(out, c.SHA)
		}
	}
	return out, f.call("Touching")
}
func (f *fakeEffects) Settle(_ context.Context, id string, observed []Observed) (bool, error) {
	if err := f.call("Settle"); err != nil {
		return false, err
	}
	if f.refuse[id] {
		return false, nil
	}
	if f.settled == nil {
		f.settled = map[string][]Observed{}
	}
	f.settled[id] = observed
	f.snap.Items = slices.DeleteFunc(slices.Clone(f.snap.Items), func(it Item) bool { return it.ID == id })
	return true, nil
}
func (f *fakeEffects) Finish(_ context.Context, move Move) error {
	if err := f.call("Finish"); err != nil {
		return err
	}
	f.moves = append(f.moves, move)
	f.cursor = move.Tip
	return nil
}

func run(t *testing.T, f *fakeEffects, tip string) {
	t.Helper()
	if err := Run(context.Background(), f, tip); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeEffects) onlyMove(t *testing.T, want Move) {
	t.Helper()
	if len(f.moves) != 1 || !reflect.DeepEqual(f.moves[0], want) {
		t.Fatalf("moves = %+v, want one %+v", f.moves, want)
	}
}

func TestRunMovesTheCursorWithoutMatching(t *testing.T) {
	named := []Commit{{SHA: "c1", Subject: "finish item-a"}}
	items := Snapshot{Items: []Item{{ID: "item-a"}}}
	for _, tc := range []struct {
		name  string
		fx    fakeEffects
		calls []string
		want  []Move
	}{
		{"equal tip", fakeEffects{cursor: "tip"}, []string{"Cursor"}, nil},
		{"bootstrap", fakeEffects{commits: named, snap: items}, []string{"Cursor", "Finish"},
			[]Move{{Tip: "tip", Initialized: &CursorInitialized{CursorSHA: "tip"}}}},
		{"rewritten history", fakeEffects{cursor: "old", rewritten: true, commits: named, snap: items}, []string{"Cursor", "Ancestor", "Finish"},
			[]Move{{Tip: "tip", Rewritten: &CursorRewritten{OldCursor: "old", NewHead: "tip"}}}},
		{"only local landings", fakeEffects{cursor: "old", commits: named, landed: []string{"c1"}, snap: items},
			[]string{"Cursor", "Ancestor", "Commits", "Landings", "Finish"}, []Move{{Tip: "tip"}}},
		{"landing without a receipt yet", fakeEffects{cursor: "old", commits: named, inProgress: []string{"c1"}, snap: items},
			[]string{"Cursor", "Ancestor", "Commits", "Landings"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run(t, &tc.fx, "tip")
			if !slices.Equal(tc.fx.calls, tc.calls) {
				t.Errorf("effects = %v, want %v", tc.fx.calls, tc.calls)
			}
			if !reflect.DeepEqual(tc.fx.moves, tc.want) {
				t.Errorf("moves = %+v, want %+v", tc.fx.moves, tc.want)
			}
		})
	}
}

func TestRunSettlesOnceWithOneObservationPerCommit(t *testing.T) {
	f := &fakeEffects{
		cursor:  "old",
		commits: []Commit{{SHA: "c1", Subject: "start (FB-7)"}, {SHA: "c2", Subject: "finish item-a"}},
		paths:   map[string][]string{"c1": {"a.go"}, "c2": {"b.go"}},
		snap: Snapshot{
			Items: []Item{{ID: "item-a", Fence: []string{"*.go"}}, {ID: "item-b", Fence: []string{"b.go"}}},
			Links: []Link{{ItemID: "item-a", ExternalID: "FB-7"}},
		},
	}
	run(t, f, "c2")
	want := map[string][]Observed{"item-a": {
		{CommitSHA: "c1", ItemID: "item-a", MatchKind: "external-ticket", ExternalTickets: []string{"FB-7"}, Subject: "start (FB-7)", ChangedPaths: []string{"a.go"}},
		{CommitSHA: "c2", ItemID: "item-a", MatchKind: "explicit-id", ExternalTickets: []string{"FB-7"}, Subject: "finish item-a", ChangedPaths: []string{"b.go"}},
	}}
	if !reflect.DeepEqual(f.settled, want) {
		t.Errorf("settled = %+v, want %+v", f.settled, want)
	}
	f.onlyMove(t, Move{Tip: "c2", Candidates: []CandidateSeen{{CommitSHA: "c2", ItemID: "item-b", Subject: "finish item-a", OverlappingPaths: []string{"b.go"}}}})
}

func TestRunHoldsTheCursorForAClaimedItem(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("claim after snapshot %v", late), func(t *testing.T) {
			f := &fakeEffects{
				cursor:  "old",
				commits: []Commit{{SHA: "c1", Subject: "finish item-a and item-b"}},
				snap:    Snapshot{Items: []Item{{ID: "item-a"}, {ID: "item-b"}}},
			}
			if late {
				f.refuse = map[string]bool{"item-a": true}
			} else {
				f.snap.Claimed = map[string]bool{"item-a": true}
			}
			run(t, f, "c1")
			if f.settled["item-a"] != nil || f.settled["item-b"] == nil || len(f.moves) != 0 {
				t.Fatalf("with a claim on item-a: settled %v, moves %v", f.settled, f.moves)
			}
			f.refuse, f.snap.Claimed = nil, nil
			run(t, f, "c1")
			if f.settled["item-a"] == nil || len(f.moves) != 1 {
				t.Fatalf("after the claim ended: settled %v, moves %v", f.settled, f.moves)
			}
		})
	}
}

func TestRunAttributesDocumentSync(t *testing.T) {
	synced := []DocSynced{{ItemID: "item-doc", DocPaths: []string{"docs/a.md"}}}
	commits := []Commit{{SHA: "c1", Subject: "docs"}, {SHA: "c2", Subject: "code"}}
	doc := func(sha, subject string, paths ...string) []Observed {
		return []Observed{{CommitSHA: sha, ItemID: "item-doc", MatchKind: "doc-sync", ExternalTickets: []string{}, Subject: subject, ChangedPaths: append([]string{}, paths...)}}
	}
	for _, tc := range []struct {
		name   string
		paths  map[string][]string
		landed []string
		want   []Observed
	}{
		{"the commit that changed the document", map[string][]string{"c1": {"docs/a.md"}, "c2": {"b.go"}}, nil, doc("c1", "docs", "docs/a.md")},
		{"the tip when none did", nil, nil, doc("c2", "code")},
		{"nothing when a local landing did", map[string][]string{"c2": {"docs/a.md"}}, []string{"c2"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeEffects{cursor: "old", commits: commits, paths: tc.paths, landed: tc.landed, snap: Snapshot{Synced: synced}}
			run(t, f, "c2")
			f.onlyMove(t, Move{Tip: "c2", Observed: tc.want})
			if f.settled != nil {
				t.Errorf("settled %v: document sync had already resolved the item", f.settled)
			}
		})
	}
}

func TestRunOverTheLimitSkipsThePathScan(t *testing.T) {
	f := &fakeEffects{cursor: "old", paths: map[string][]string{"c3": {"docs/a.md"}}, snap: Snapshot{
		Items:  []Item{{ID: "item-a"}, {ID: "item-b", Fence: []string{"**"}}},
		Synced: []DocSynced{{ItemID: "item-doc", DocPaths: []string{"docs/a.md"}}},
	}}
	for i := range MaxExternalCommitsPerPass + 1 {
		f.commits = append(f.commits, Commit{SHA: fmt.Sprintf("c%d", i), Subject: "work"})
	}
	f.commits[7].Subject = "finish item-a"
	run(t, f, "c50")
	if f.settled["item-a"] == nil {
		t.Error("an item named in a large batch was not settled")
	}
	f.onlyMove(t, Move{Tip: "c50",
		Truncated: &Truncated{CursorSHA: "old", Tip: "c50", ExternalCount: 51, Limit: 50},
		Observed:  []Observed{{CommitSHA: "c3", ItemID: "item-doc", MatchKind: "doc-sync", ExternalTickets: []string{}, Subject: "work", ChangedPaths: []string{"docs/a.md"}}},
	})
	reads := 0
	for _, c := range f.calls {
		if c == "ChangedPaths" {
			reads++
		}
	}
	if reads != 2 {
		t.Errorf("read the paths of %d commits, want only the 2 that settle an item", reads)
	}
}

func TestRunKeepsTheCursorOnAnyError(t *testing.T) {
	for _, effect := range []string{"Cursor", "Ancestor", "Commits", "Landings", "Snapshot", "ChangedPaths", "Settle", "Finish"} {
		t.Run(effect, func(t *testing.T) {
			f := &fakeEffects{cursor: "old", fail: effect,
				commits: []Commit{{SHA: "c1", Subject: "finish item-a"}}, snap: Snapshot{Items: []Item{{ID: "item-a"}}}}
			if err := Run(context.Background(), f, "c1"); !errors.Is(err, errTransient) {
				t.Fatalf("Run = %v, want the %s error", err, effect)
			}
			if f.cursor != "old" || len(f.moves) != 0 {
				t.Fatalf("the cursor moved to %s", f.cursor)
			}
			f.fail = ""
			run(t, f, "c1")
			if f.settled["item-a"] == nil || f.cursor != "c1" {
				t.Fatalf("the retry settled %v and left the cursor at %s", f.settled, f.cursor)
			}
		})
	}
}

func TestPlanTask(t *testing.T) {
	for _, tc := range []struct{ item, ref, want string }{
		{"item-origin-eoc4", "docs/p.md#task-eoc4-run-the-pass", "eoc4"},
		{"item-origin-wave-2b", "docs/p.md#task-wave-2b-run-the-pass", "wave-2b"},
		{"item-renamed", "docs/p.md#task-eoc4-run", "eoc4"},
		{"item-a", "docs/p.md#other", ""},
		{"item-a", "", ""},
	} {
		if got := PlanTask(tc.item, tc.ref); got != tc.want {
			t.Errorf("PlanTask(%q, %q) = %q, want %q", tc.item, tc.ref, got, tc.want)
		}
	}
}

func TestParseLog(t *testing.T) {
	got, err := ParseLog("a\x00one\x00body\n\nTillr-Task: x1\n\x00Tillr-Task: x1\n\x00b\x00two\x00\x00\x00")
	want := []Commit{{SHA: "a", Subject: "one", Body: "body\n\nTillr-Task: x1\n", Trailers: []Trailer{{Key: "Tillr-Task", Value: "x1"}}}, {SHA: "b", Subject: "two"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseLog = %+v, %v", got, err)
	}
	if _, err := ParseLog("a\x00one\x00"); err == nil {
		t.Error("a short record parsed")
	}
}
