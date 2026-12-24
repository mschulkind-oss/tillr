package originreconcile

import (
	"fmt"
	"reflect"
	"testing"
)

// settled is the compact form a test compares: which item a commit settled and by which form.
type settled struct {
	commit string
	item   string
	kind   Kind
}

func settledOf(r Result) []settled {
	var out []settled
	for _, s := range r.Settlements {
		out = append(out, settled{s.CommitSHA, s.ItemID, s.Kind})
	}
	return out
}

func commitWith(subject string, trailers ...Trailer) Commit {
	return Commit{SHA: "c1", Subject: subject, Trailers: trailers}
}

func openItem(id string) Item {
	return Item{ID: id, Title: "title of " + id, State: "open"}
}

// TestTier1Forms covers each explicit-metadata form that settles an item, and the
// forms that must not (a bare task id, a task id without the task context).
func TestTier1Forms(t *testing.T) {
	cases := []struct {
		name   string
		commit Commit
		items  []Item
		links  []Link
		want   []settled
	}{
		{
			name:   "open item id in the subject",
			commit: commitWith("fix item-foo"),
			items:  []Item{openItem("item-foo")},
			want:   []settled{{"c1", "item-foo", KindItemID}},
		},
		{
			name:   "open item id in parentheses in the body",
			commit: Commit{SHA: "c1", Subject: "fix", Body: "see (item-foo) for context"},
			items:  []Item{openItem("item-foo")},
			want:   []settled{{"c1", "item-foo", KindItemID}},
		},
		{
			name:   "external ticket id linked to one open item",
			commit: commitWith("ABC-7: tighten the scope"),
			items:  []Item{openItem("item-foo")},
			links:  []Link{{ItemID: "item-foo", ExternalID: "ABC-7"}},
			want:   []settled{{"c1", "item-foo", KindExternalTicket}},
		},
		{
			name:   "external ticket id in a bracketed title prefix",
			commit: commitWith("fix ABC-8 timeout"),
			items:  []Item{{ID: "item-bar", Title: "[ABC-8] timeout", State: "open"}},
			want:   []settled{{"c1", "item-bar", KindExternalTicket}},
		},
		{
			name:   "plan task id after the word task",
			commit: commitWith("land task so1 of the plan"),
			items:  []Item{{ID: "item-p", State: "open", PlanTaskID: "so1"}},
			want:   []settled{{"c1", "item-p", KindPlanTask}},
		},
		{
			name:   "plan task id in parentheses",
			commit: commitWith("land it (so1)"),
			items:  []Item{{ID: "item-p", State: "open", PlanTaskID: "so1"}},
			want:   []settled{{"c1", "item-p", KindPlanTask}},
		},
		{
			name:   "plan task id in square brackets",
			commit: commitWith("land it [so1]"),
			items:  []Item{{ID: "item-p", State: "open", PlanTaskID: "so1"}},
			want:   []settled{{"c1", "item-p", KindPlanTask}},
		},
		{
			name:   "plan task id in a Tillr-Task trailer",
			commit: commitWith("land it", Trailer{Key: "Tillr-Task", Value: "so1"}),
			items:  []Item{{ID: "item-p", State: "open", PlanTaskID: "so1"}},
			want:   []settled{{"c1", "item-p", KindPlanTask}},
		},
		{
			name:   "a bare plan task id without task context does not settle",
			commit: commitWith("so1 fixes things"),
			items:  []Item{{ID: "item-p", State: "open", PlanTaskID: "so1"}},
			want:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := settledOf(Match([]Commit{tc.commit}, "tip", tc.items, tc.links, nil))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("settled = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTier1DelimiterBoundaries: an id is a match only as a whole token. An id that is a
// prefix of, or a suffix of, another token does not match.
func TestTier1DelimiterBoundaries(t *testing.T) {
	cases := []struct {
		name   string
		commit Commit
		items  []Item
		links  []Link
		want   []settled
	}{
		{
			name:   "item id is a prefix of a longer token",
			commit: commitWith("fix item-foo-bar"),
			items:  []Item{openItem("item-foo")},
			want:   nil,
		},
		{
			name:   "item id is a suffix of a longer token",
			commit: commitWith("fix xitem-foo"),
			items:  []Item{openItem("item-foo")},
			want:   nil,
		},
		{
			name:   "item id followed by punctuation still matches",
			commit: commitWith("fix item-foo, then more"),
			items:  []Item{openItem("item-foo")},
			want:   []settled{{"c1", "item-foo", KindItemID}},
		},
		{
			name:   "external id is a prefix of a longer external token",
			commit: commitWith("ABC-10 changed"),
			items:  []Item{openItem("item-foo")},
			links:  []Link{{ItemID: "item-foo", ExternalID: "ABC-1"}},
			want:   nil,
		},
		{
			name:   "plan task id is a prefix of a longer task id",
			commit: commitWith("land task so1x"),
			items:  []Item{{ID: "item-p", State: "open", PlanTaskID: "so1"}},
			want:   nil,
		},
		{
			name:   "plan task id inside a longer word after task",
			commit: commitWith("land task_so1 here"),
			items:  []Item{{ID: "item-p", State: "open", PlanTaskID: "so1"}},
			want:   nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := settledOf(Match([]Commit{tc.commit}, "tip", tc.items, tc.links, nil))
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("settled = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestTier1IgnoresTerminalItems: an item already in a terminal state is never settled by
// any Tier-1 form, so it is also not a Tier-3 candidate.
func TestTier1IgnoresTerminalItems(t *testing.T) {
	terminal := Item{ID: "item-done", Title: "[ABC-9] done", State: "done", Terminal: true, PlanTaskID: "so9",
		Fence: []string{"tools/x/"}}
	links := []Link{{ItemID: "item-done", ExternalID: "ABC-9"}}
	commit := Commit{SHA: "c1", Subject: "fix item-done ABC-9 (so9)", Paths: []string{"tools/x/a.go"}}
	r := Match([]Commit{commit}, "tip", []Item{terminal}, links, nil)
	if len(r.Settlements) != 0 || len(r.Candidates) != 0 {
		t.Fatalf("terminal item was matched: settlements=%v candidates=%v", r.Settlements, r.Candidates)
	}
}

// TestAmbiguousDowngrades: an external ticket id or plan task id that names two or more
// open items is not a Tier-1 match. The commit settles nothing through that form.
func TestAmbiguousDowngrades(t *testing.T) {
	t.Run("external id linked to two open items", func(t *testing.T) {
		items := []Item{openItem("item-a"), openItem("item-b")}
		links := []Link{{ItemID: "item-a", ExternalID: "ABC-7"}, {ItemID: "item-b", ExternalID: "ABC-7"}}
		r := Match([]Commit{commitWith("ABC-7 fix")}, "tip", items, links, nil)
		if len(r.Settlements) != 0 {
			t.Fatalf("ambiguous external id settled %v", settledOf(r))
		}
	})
	t.Run("external id in title prefix of two open items", func(t *testing.T) {
		items := []Item{
			{ID: "item-a", Title: "[ABC-8] one", State: "open"},
			{ID: "item-b", Title: "[ABC-8] two", State: "open"},
		}
		r := Match([]Commit{commitWith("ABC-8 fix")}, "tip", items, nil, nil)
		if len(r.Settlements) != 0 {
			t.Fatalf("ambiguous title prefix settled %v", settledOf(r))
		}
	})
	t.Run("plan task id on two open sync-plan items", func(t *testing.T) {
		items := []Item{
			{ID: "item-a", State: "open", PlanTaskID: "so1"},
			{ID: "item-b", State: "open", PlanTaskID: "so1"},
		}
		r := Match([]Commit{commitWith("land (so1)")}, "tip", items, nil, nil)
		if len(r.Settlements) != 0 {
			t.Fatalf("ambiguous task id settled %v", settledOf(r))
		}
	})
	t.Run("ambiguous external id downgrades to a Tier-3 candidate on path overlap", func(t *testing.T) {
		items := []Item{
			{ID: "item-a", State: "open", Fence: []string{"tools/x/"}},
			{ID: "item-b", State: "open", Fence: []string{"tools/x/"}},
		}
		links := []Link{{ItemID: "item-a", ExternalID: "ABC-7"}, {ItemID: "item-b", ExternalID: "ABC-7"}}
		commit := Commit{SHA: "c1", Subject: "ABC-7 fix", Paths: []string{"tools/x/a.go"}}
		r := Match([]Commit{commit}, "tip", items, links, nil)
		if len(r.Settlements) != 0 {
			t.Fatalf("ambiguous external id settled %v", settledOf(r))
		}
		if got := candidateItems(r); !reflect.DeepEqual(got, []string{"item-a", "item-b"}) {
			t.Fatalf("candidates = %v, want both items", got)
		}
	})
}

// TestOneCommitSettlesSeveralItems: a single commit that names several open items settles
// each one. An item reached by two forms is settled once, by the strongest form.
func TestOneCommitSettlesSeveralItems(t *testing.T) {
	items := []Item{
		openItem("item-a"),
		openItem("item-b"),
		{ID: "item-p", State: "open", PlanTaskID: "so1"},
		openItem("item-c"),
	}
	links := []Link{{ItemID: "item-c", ExternalID: "ABC-3"}}
	commit := Commit{SHA: "c1", Subject: "squash: item-b and item-a, ABC-3, (so1)", Body: "also item-c"}
	r := Match([]Commit{commit}, "tip", items, links, nil)
	want := []settled{
		{"c1", "item-a", KindItemID},
		{"c1", "item-b", KindItemID},
		{"c1", "item-c", KindItemID},
		{"c1", "item-p", KindPlanTask},
	}
	if got := settledOf(r); !reflect.DeepEqual(got, want) {
		t.Fatalf("settled = %v, want %v", got, want)
	}
}

// TestDuplicateFormsSettleOnce: an item named by its id and by its linked external ticket
// in the same commit is one settlement, by the item-id form.
func TestDuplicateFormsSettleOnce(t *testing.T) {
	items := []Item{openItem("item-a")}
	links := []Link{{ItemID: "item-a", ExternalID: "ABC-7"}}
	r := Match([]Commit{commitWith("item-a closes ABC-7")}, "tip", items, links, nil)
	want := []settled{{"c1", "item-a", KindItemID}}
	if got := settledOf(r); !reflect.DeepEqual(got, want) {
		t.Fatalf("settled = %v, want %v", got, want)
	}
}

func candidateItems(r Result) []string {
	var out []string
	for _, c := range r.Candidates {
		out = append(out, c.ItemID)
	}
	return out
}

// TestTier3Candidates covers path-overlap candidates, their suppression above the per-pass
// commit limit, and the rule that a Tier-1 settled item is not also a candidate.
func TestTier3Candidates(t *testing.T) {
	fenced := Item{ID: "item-f", State: "open", Fence: []string{"tools/x/"}, Paths: []string{"docs/a.md"}}

	t.Run("path inside the fence is a candidate with the overlapping paths", func(t *testing.T) {
		commit := Commit{SHA: "c1", Subject: "unrelated", Paths: []string{"tools/x/a.go", "README.md"}}
		r := Match([]Commit{commit}, "tip", []Item{fenced}, nil, nil)
		want := []Candidate{{CommitSHA: "c1", ItemID: "item-f", Subject: "unrelated", OverlappingPaths: []string{"tools/x/a.go"}}}
		if !reflect.DeepEqual(r.Candidates, want) {
			t.Fatalf("candidates = %+v, want %+v", r.Candidates, want)
		}
		if len(r.Settlements) != 0 {
			t.Fatalf("path overlap alone settled %v", settledOf(r))
		}
	})
	t.Run("declared paths overlap as well as the fence", func(t *testing.T) {
		commit := Commit{SHA: "c1", Subject: "unrelated", Paths: []string{"docs/a.md"}}
		r := Match([]Commit{commit}, "tip", []Item{fenced}, nil, nil)
		if got := candidateItems(r); !reflect.DeepEqual(got, []string{"item-f"}) {
			t.Fatalf("candidates = %v, want item-f", got)
		}
	})
	t.Run("no path overlap is no candidate", func(t *testing.T) {
		commit := Commit{SHA: "c1", Subject: "unrelated", Paths: []string{"other/b.go"}}
		r := Match([]Commit{commit}, "tip", []Item{fenced}, nil, nil)
		if len(r.Candidates) != 0 {
			t.Fatalf("candidates = %+v, want none", r.Candidates)
		}
	})
	t.Run("a Tier-1 settled item is not also a candidate", func(t *testing.T) {
		commit := Commit{SHA: "c1", Subject: "fix item-f", Paths: []string{"tools/x/a.go"}}
		r := Match([]Commit{commit}, "tip", []Item{fenced}, nil, nil)
		if len(r.Candidates) != 0 {
			t.Fatalf("settled item became a candidate: %+v", r.Candidates)
		}
		if got := settledOf(r); !reflect.DeepEqual(got, []settled{{"c1", "item-f", KindItemID}}) {
			t.Fatalf("settled = %v", got)
		}
	})
	t.Run("terminal item with path overlap is no candidate", func(t *testing.T) {
		done := fenced
		done.State, done.Terminal = "done", true
		commit := Commit{SHA: "c1", Subject: "unrelated", Paths: []string{"tools/x/a.go"}}
		r := Match([]Commit{commit}, "tip", []Item{done}, nil, nil)
		if len(r.Candidates) != 0 {
			t.Fatalf("terminal item became a candidate: %+v", r.Candidates)
		}
	})
}

// batchOf builds n external commits, each touching tools/x/, none naming an item.
func batchOf(n int) []Commit {
	out := make([]Commit, n)
	for i := range out {
		out[i] = Commit{SHA: fmt.Sprintf("c%03d", i), Subject: "unrelated", Paths: []string{"tools/x/a.go"}}
	}
	return out
}

func TestTier3SuppressedAboveFiftyCommits(t *testing.T) {
	fenced := Item{ID: "item-f", State: "open", Fence: []string{"tools/x/"}}
	t.Run("exactly the limit keeps candidates", func(t *testing.T) {
		r := Match(batchOf(MaxExternalCommitsPerPass), "tip", []Item{fenced}, nil, nil)
		if len(r.Candidates) != MaxExternalCommitsPerPass || r.Truncated {
			t.Fatalf("candidates=%d truncated=%v, want %d and false", len(r.Candidates), r.Truncated, MaxExternalCommitsPerPass)
		}
	})
	t.Run("one above the limit suppresses candidates and marks truncation", func(t *testing.T) {
		r := Match(batchOf(MaxExternalCommitsPerPass+1), "tip", []Item{fenced}, nil, nil)
		if len(r.Candidates) != 0 || !r.Truncated {
			t.Fatalf("candidates=%d truncated=%v, want 0 and true", len(r.Candidates), r.Truncated)
		}
	})
	t.Run("tier-1 settlement still runs above the limit", func(t *testing.T) {
		batch := batchOf(MaxExternalCommitsPerPass + 1)
		batch[3].Subject = "fix item-f"
		r := Match(batch, "tip", []Item{fenced}, nil, nil)
		if got := settledOf(r); !reflect.DeepEqual(got, []settled{{"c003", "item-f", KindItemID}}) {
			t.Fatalf("settled = %v", got)
		}
		if len(r.Candidates) != 0 || !r.Truncated {
			t.Fatalf("candidates=%d truncated=%v", len(r.Candidates), r.Truncated)
		}
	})
}

// TestTier2Attribution: an item document sync resolved is attributed to the latest batch
// commit that touched one of its document paths, and falls back to the tip when none did.
func TestTier2Attribution(t *testing.T) {
	docs := []string{"docs/design/x.md", "docs/plan/x.md", "docs/roadmap.md"}
	synced := []DocSynced{{ItemID: "item-d", DocPaths: docs}}
	batch := []Commit{
		{SHA: "c1", Subject: "a", Paths: []string{"docs/design/x.md"}},
		{SHA: "c2", Subject: "b", Paths: []string{"docs/design/x.md", "tools/y.go"}},
		{SHA: "c3", Subject: "c", Paths: []string{"tools/z.go"}},
	}

	t.Run("latest touching commit wins", func(t *testing.T) {
		r := Match(batch, "tip", nil, nil, synced)
		want := []settled{{"c2", "item-d", KindDocSync}}
		if got := settledOf(r); !reflect.DeepEqual(got, want) {
			t.Fatalf("settled = %v, want %v", got, want)
		}
	})
	t.Run("falls back to the tip when no batch commit touched a document", func(t *testing.T) {
		untouched := []Commit{{SHA: "c1", Subject: "a", Paths: []string{"tools/z.go"}}}
		r := Match(untouched, "tip", nil, nil, synced)
		want := []settled{{"tip", "item-d", KindDocSync}}
		if got := settledOf(r); !reflect.DeepEqual(got, want) {
			t.Fatalf("settled = %v, want %v", got, want)
		}
	})
	t.Run("a Tier-1 settled item is not settled again by document sync", func(t *testing.T) {
		items := []Item{openItem("item-d")}
		named := []Commit{{SHA: "c1", Subject: "fix item-d", Paths: []string{"docs/design/x.md"}}}
		r := Match(named, "tip", items, nil, synced)
		want := []settled{{"c1", "item-d", KindItemID}}
		if got := settledOf(r); !reflect.DeepEqual(got, want) {
			t.Fatalf("settled = %v, want %v", got, want)
		}
	})
}

// TestLocalLandingFilter removes exactly the commits recorded as local landings, keeps the
// order of the rest, and leaves the batch alone when no landing is recorded.
func TestLocalLandingFilter(t *testing.T) {
	cases := []struct {
		name    string
		commits []string
		landed  []string
		want    []string
	}{
		{"one local landing removed", []string{"a", "b", "c"}, []string{"b"}, []string{"a", "c"}},
		{"all local landings removed", []string{"a", "b"}, []string{"a", "b"}, nil},
		{"no recorded landing keeps all", []string{"a", "b"}, nil, []string{"a", "b"}},
		{"a landed sha outside the range changes nothing", []string{"a"}, []string{"z"}, []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FilterLocalLandings(tc.commits, tc.landed); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("FilterLocalLandings = %v, want %v", got, tc.want)
			}
		})
	}
}
