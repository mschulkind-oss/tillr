package designsettle

import "testing"

func TestLandingVerdict(t *testing.T) {
	for _, tc := range []struct {
		active bool
		stage  string
		want   string
	}{
		{true, "DECIDED", LandingHold},
		{true, "SKETCH", LandingHold},
		{false, "DECIDED", LandingLand},
		{false, "", LandingLand},
		{false, "SKETCH", LandingRework},
	} {
		if got := LandingVerdict(tc.active, tc.stage); got != tc.want {
			t.Errorf("LandingVerdict(%v,%q)=%s want %s", tc.active, tc.stage, got, tc.want)
		}
	}
}

func TestPieceActionAndIDs(t *testing.T) {
	if PieceActionFor("landed", false) != PieceFollowup || PieceActionFor("in-progress", true) != PieceForward || PieceActionFor("in-queue", false) != PieceNone {
		t.Fatal("piece action mapping")
	}
	doc := "docs/design/x.md"
	if !IsPieceID(doc, "item-x-s1") || IsPieceID(doc, "item-design-x") || IsPieceID(doc, "item-help-x-1") || IsPieceID(doc, "item-followup-x-1") {
		t.Fatal("piece id classification")
	}
	if FollowupItemID(doc, "item-x-s1", "b1") != FollowupItemID(doc, "item-x-s1", "b1") || FollowupItemID(doc, "item-x-s1", "b1") == FollowupItemID(doc, "item-x-s1", "b2") {
		t.Fatal("follow-up id must be deterministic per piece and batch")
	}
}
