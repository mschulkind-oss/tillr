package waveshaper

import "testing"

func TestWaveShaperFingerprint(t *testing.T) {
	base := SnapshotItem{
		ID:          "item-a",
		Title:       "Title",
		RequestText: "Request",
		Criteria:    []SnapshotCriterion{{ID: "c1", Text: "first"}, {ID: "c2", Text: "second"}},
		Files:       []string{"a.go"},
	}
	fp := Fingerprint(base)
	if fp != Fingerprint(base) {
		t.Fatal("the fingerprint of one item is not stable")
	}
	for name, edit := range map[string]func(*SnapshotItem){
		"title":           func(it *SnapshotItem) { it.Title = "Other" },
		"request text":    func(it *SnapshotItem) { it.RequestText = "Other" },
		"criterion text":  func(it *SnapshotItem) { it.Criteria[1].Text = "other" },
		"criterion ID":    func(it *SnapshotItem) { it.Criteria[0].ID = "c9" },
		"criteria order":  func(it *SnapshotItem) { it.Criteria[0], it.Criteria[1] = it.Criteria[1], it.Criteria[0] },
		"criterion added": func(it *SnapshotItem) { it.Criteria = append(it.Criteria, SnapshotCriterion{ID: "c3"}) },
	} {
		edited := base
		edited.Criteria = append([]SnapshotCriterion(nil), base.Criteria...)
		edit(&edited)
		if Fingerprint(edited) == fp {
			t.Fatalf("editing the %s did not change the fingerprint", name)
		}
	}
	// Progress is not an edit: the predicted files and the item's ID are outside the fingerprint.
	unchanged := base
	unchanged.Files = []string{"b.go"}
	if Fingerprint(unchanged) != fp {
		t.Fatal("changing the predicted files changed the fingerprint")
	}
}
