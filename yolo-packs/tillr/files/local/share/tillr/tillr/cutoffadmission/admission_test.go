package cutoffadmission

import (
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/heavy"
)

var rankCutoff = &heavy.MilestoneCutoff{Target: "r-00080", Kind: "rank", Rank: "r-00080"}

func TestDecideHoldsAPastCutoffItemWithoutAStoredCredential(t *testing.T) {
	// A defect- name grants nothing: the stored door and kind are what count. Each case is
	// an item named like a repair, past the cutoff, with the stored facts it lacks.
	cases := []struct {
		name    string
		subject Subject
		missing string
	}{
		{"name only, no stored door", Subject{ItemID: "defect-tool-x", Rank: "zz"}, "no intake_source is stored"},
		{"door generated, kind missing", Subject{ItemID: "defect-tool-x", IntakeSource: definition.IntakeSourceGenerated, Rank: "zz"}, "intake_source is generated but no repair kind is stored"},
		{"apply door, defect name", Subject{ItemID: "defect-tool-x", IntakeSource: definition.IntakeSourceApply, Rank: "zz"}, ""},
		{"owner-comment follow-up, generated, no kind", Subject{ItemID: "item-followup-1", IntakeSource: definition.IntakeSourceGenerated, Rank: "zz"}, "intake_source is generated but no repair kind is stored"},
		{"unknown kind", Subject{ItemID: "defect-tool-x", IntakeSource: definition.IntakeSourceGenerated, RepairKind: "bogus", Rank: "zz"}, `repair kind "bogus" is not a known repair kind`},
		{"kind without generated door", Subject{ItemID: "defect-tool-x", IntakeSource: definition.IntakeSourceRequest, RepairKind: RepairDefect, Rank: "zz"}, `repair kind "defect" needs intake_source "generated", not "request"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := Decide(rankCutoff, tc.subject, false)
			if !v.Held {
				t.Fatalf("Decide(%+v) = %+v, want held", tc.subject, v)
			}
			if v.Credential != "" || v.Inside {
				t.Fatalf("held item carries a credential or inside flag: %+v", v)
			}
			if v.Missing != tc.missing {
				t.Fatalf("Missing = %q, want %q", v.Missing, tc.missing)
			}
		})
	}
}

func TestDecideAdmitsEveryRepairKindThatTheLoopFiles(t *testing.T) {
	// Each kind the loop files, with the door its filing code stamps, runs past the cutoff.
	kinds := []string{RepairTrunkFixer, RepairDefect, RepairFlakyCheck, RepairSlowCheck, RepairHeavyCheck, RepairRemoteSync, RepairDisabledTest}
	for _, kind := range kinds {
		v := Decide(rankCutoff, Subject{ItemID: "any-id", IntakeSource: definition.IntakeSourceGenerated, RepairKind: kind, Rank: "zz"}, false)
		if v.Held || v.Credential != CredentialRepair {
			t.Fatalf("kind %q: Decide = %+v, want admitted on a repair credential", kind, v)
		}
	}
}

func TestDecideIgnoresTheIDForAdmission(t *testing.T) {
	// Renaming a repair's ID changes nothing: the stored door and kind decide.
	for _, id := range []string{"fixer-main-abc123456789", "defect-x", "slow-check-x", "item-anything"} {
		v := Decide(rankCutoff, Subject{ItemID: id, IntakeSource: definition.IntakeSourceGenerated, RepairKind: RepairSlowCheck, Rank: "zz"}, false)
		if v.Held {
			t.Fatalf("id %q with stored repair credential held: %+v", id, v)
		}
	}
}

func TestDecideExpressCredential(t *testing.T) {
	cases := []struct {
		name    string
		subject Subject
		held    bool
	}{
		{"express at the cutoff rank", Subject{ItemID: "item-a", Express: true, Rank: "r-00080"}, false},
		{"express above the cutoff rank", Subject{ItemID: "item-a", Express: true, Rank: "r-00010"}, false},
		{"express with no rank", Subject{ItemID: "item-a", Express: true}, false},
		{"express below the cutoff rank", Subject{ItemID: "item-a", Express: true, Rank: "r-00090"}, true},
		{"not express", Subject{ItemID: "item-a", Rank: "r-00090"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := Decide(rankCutoff, tc.subject, false)
			if v.Held != tc.held {
				t.Fatalf("Decide = %+v, want held=%v", v, tc.held)
			}
			if !tc.held && v.Credential != CredentialExpress && !v.Inside {
				t.Fatalf("admitted express item has no express credential: %+v", v)
			}
		})
	}
}

func TestDecideInsideNeedsNoCredential(t *testing.T) {
	if v := Decide(nil, Subject{ItemID: "item-a"}, false); v.Held || !v.Inside {
		t.Fatalf("no cutoff: %+v, want inside", v)
	}
	if v := Decide(&heavy.MilestoneCutoff{Kind: "rank"}, Subject{ItemID: "item-a"}, false); v.Held || !v.Inside {
		t.Fatalf("cutoff with no rank: %+v, want inside", v)
	}
	if v := Decide(rankCutoff, Subject{ItemID: "item-a", Rank: "r-00080"}, false); v.Held || !v.Inside {
		t.Fatalf("ranked at the cutoff: %+v, want inside", v)
	}
	item := &heavy.MilestoneCutoff{Kind: "item", ItemID: "item-cut", Rank: "r-00080", Target: "item-cut"}
	if v := Decide(item, Subject{ItemID: "item-cut", Rank: "zz"}, false); v.Held || !v.Inside {
		t.Fatalf("the named item: %+v, want inside", v)
	}
}

func TestDecideMilestoneMembershipDecidesMilestoneCutoffs(t *testing.T) {
	ms := &heavy.MilestoneCutoff{Kind: "milestone", Milestone: "Milestone 2", Target: "Milestone 2", Rank: "r-00080"}
	if v := Decide(ms, Subject{ItemID: "item-a", Rank: "zz"}, true); v.Held || !v.Inside {
		t.Fatalf("admitted member: %+v, want inside", v)
	}
	// A milestone cutoff ignores lexical rank: an item ranked before the cutoff but outside
	// the milestone is held.
	if v := Decide(ms, Subject{ItemID: "item-a", Rank: "r-00010"}, false); !v.Held {
		t.Fatalf("lexically earlier non-member: %+v, want held", v)
	}
	// A repair still runs past a milestone cutoff on its credential.
	repair := Subject{ItemID: "defect-x", IntakeSource: definition.IntakeSourceGenerated, RepairKind: RepairDefect, Rank: "zz"}
	if v := Decide(ms, repair, false); v.Held || v.Credential != CredentialRepair {
		t.Fatalf("repair past milestone cutoff: %+v, want repair credential", v)
	}
}

func TestDecideItemCutoffNamesOnlyThatItem(t *testing.T) {
	item := &heavy.MilestoneCutoff{Kind: "item", ItemID: "item-cut", Rank: "r-00080", Target: "item-cut"}
	if v := Decide(item, Subject{ItemID: "item-other", Rank: "zz"}, false); !v.Held {
		t.Fatalf("other item past an item cutoff: %+v, want held", v)
	}
}

func TestValidRepairKindIsTheClosedList(t *testing.T) {
	for kind := range RepairKindPrefixes() {
		if !ValidRepairKind(kind) {
			t.Fatalf("listed kind %q is not valid", kind)
		}
	}
	for _, kind := range []string{"", "revert", "disable", "fixer-main-", "Defect"} {
		if ValidRepairKind(kind) {
			t.Fatalf("kind %q is valid, want rejected (the list is closed)", kind)
		}
	}
	if n := len(RepairKindPrefixes()); n != 7 {
		t.Fatalf("closed list has %d kinds, want 7", n)
	}
}
