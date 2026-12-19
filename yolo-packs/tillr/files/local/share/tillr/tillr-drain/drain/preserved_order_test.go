package drain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr/store"
)

func newOrderStore(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return path
}

func livePreserve(item, run, repo, summary string) preserved.PreservedWork {
	return preserved.PreservedWork{ItemID: item, RunID: run, Ref: preserved.Prefix + run, Repository: repo, Summary: summary, Reason: "blocked"}
}

func TestPreservedFactsListsNewestSaveFirstWithDedup(t *testing.T) {
	ctx := context.Background()
	path := newOrderStore(t)
	repo := "/repo"
	first := livePreserve("item-a", "run-1", repo, "first\n\nsecond paragraph")
	appendRunEvent(t, path, preserved.Kind, "run-1", first)
	ended := preserved.EndedWorkSaved{RunID: "run-2", ItemID: "item-a", Ref: preserved.EndedPrefix + "run-2", Repository: repo, Summary: "ended"}
	appendRunEvent(t, path, preserved.EndedKind, "run-2", ended)
	third := livePreserve("item-a", "run-3", repo, "third")
	appendRunEvent(t, path, preserved.Kind, "run-3", third)
	appendRunEvent(t, path, preserved.Kind, "run-3", third) // duplicate save of the same ref
	entries, err := lanepool.PreservedFactsList(ctx, path, "item-a")
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, e := range entries {
		refs = append(refs, e.Ref)
	}
	want := []string{preserved.Prefix + "run-3", preserved.EndedPrefix + "run-2", preserved.Prefix + "run-1"}
	if strings.Join(refs, " ") != strings.Join(want, " ") {
		t.Fatalf("listing order = %v, want %v", refs, want)
	}
	if !entries[0].Live || entries[1].Live || entries[1].RunID != "run-2" || entries[2].Repository != repo {
		t.Fatalf("entry fields wrong: %+v", entries)
	}
	facts, err := lanepool.PreservedFacts(ctx, path, "item-a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Index(facts, preserved.Prefix+"run-3") > strings.Index(facts, preserved.EndedPrefix+"run-2") {
		t.Fatalf("brief text not newest-first: %s", facts)
	}
}

func TestPreservedFactsProtectsNewestEligibleLiveDonor(t *testing.T) {
	ctx := context.Background()
	path := newOrderStore(t)
	repo := "/repo"
	donor := livePreserve("item-a", "run-donor", repo, "donor")
	appendRunEvent(t, path, preserved.Kind, "run-donor", donor)
	ended := preserved.EndedWorkSaved{RunID: "run-ended", ItemID: "item-a", Ref: preserved.EndedPrefix + "run-ended", Repository: repo, Summary: "ended"}
	appendRunEvent(t, path, preserved.EndedKind, "run-ended", ended)
	other := livePreserve("item-a", "run-other", "/elsewhere", "other repo")
	appendRunEvent(t, path, preserved.Kind, "run-other", other)
	entries, protected, err := preservedFactsWithProtectedAt(ctx, path, "item-a", repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || protected < 0 || entries[protected].Ref != donor.Ref {
		t.Fatalf("protected index %d does not name the eligible donor: %+v", protected, entries)
	}
	if entries[0].Ref == donor.Ref {
		t.Fatalf("donor should not be the newest entry in this fixture")
	}
	appendRunEvent(t, path, preserved.PrunedKind, "run-donor", donor)
	_, protected, err = preservedFactsWithProtectedAt(ctx, path, "item-a", repo)
	if err != nil {
		t.Fatal(err)
	}
	if protected < 0 {
		t.Fatalf("ended-only fallback must still protect entries[0]")
	}
}

func preservedFactsWithProtectedAt(ctx context.Context, path, item, repo string) ([]lanepool.PreservedFactEntry, int, error) {
	return preservedFactsWithProtected(ctx, path, StageSpec{ItemID: item}, repo)
}

// TestPreservedFactsKeepsProtectedDonorWholeWhenFactsTruncate buries the eligible donor
// below many newer saves from another repository, so the bounded FACTS cut falls on it.
// The donor's full entry must survive whole and the output must say it was truncated.
func TestPreservedFactsKeepsProtectedDonorWholeWhenFactsTruncate(t *testing.T) {
	ctx := context.Background()
	path := newOrderStore(t)
	repo := "/repo"
	donor := livePreserve("item-a", "run-donor", repo, "donor summary that must survive")
	appendRunEvent(t, path, preserved.Kind, "run-donor", donor)
	long := strings.Repeat("unrelated other-repo prose ", 12)
	for i := 0; i < 30; i++ {
		run := "run-other-" + string(rune('a'+i%26)) + string(rune('a'+i/26))
		appendRunEvent(t, path, preserved.Kind, run, livePreserve("item-a", run, "/elsewhere", long))
	}
	facts, err := lanepool.PreservedFacts(ctx, path, "item-a")
	if err != nil {
		t.Fatal(err)
	}
	entries, protected, err := preservedFactsWithProtectedAt(ctx, path, "item-a", repo)
	if err != nil {
		t.Fatal(err)
	}
	if protected < 0 || entries[protected].Ref != donor.Ref {
		t.Fatalf("protected index %d does not name the donor", protected)
	}
	if len(facts) <= boundedoutput.MaxBytes {
		t.Fatalf("fixture listing is %d bytes, must exceed the %d-byte bound", len(facts), boundedoutput.MaxBytes)
	}
	prot := entries[protected]
	start := strings.Index(facts, prot.Text)
	if start < 0 {
		t.Fatalf("donor entry text is not in the listing")
	}
	bound := filepath.Join(t.TempDir(), "facts.log")
	got, err := boundedoutput.BoundPreserving(facts, prot.Ref, prot.Text, prot.Compact, start, start+len(prot.Text), bound)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, prot.Text) {
		t.Fatalf("truncated FACTS lost the donor's full entry:\n%s", got)
	}
	if !strings.Contains(got, "[truncated; full output: ") {
		t.Fatalf("truncated FACTS does not say so:\n%s", got)
	}
}
