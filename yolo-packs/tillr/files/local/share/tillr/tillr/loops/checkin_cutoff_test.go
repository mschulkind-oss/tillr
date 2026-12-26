package loops

import (
	"testing"

	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/heavy"
)

// TestCheckinAboveCutoffAdmitsOnStoredFactsNotNames pins the check-in's cutoff decision to the
// shared admission: a repair-named item with no stored repair credential is held behind the
// cutoff (not counted above it), and the same item with its stored credential is above it.
func TestCheckinAboveCutoffAdmitsOnStoredFactsNotNames(t *testing.T) {
	rank := &heavy.MilestoneCutoff{Kind: "rank", Rank: "r-00080", Target: "r-00080"}
	cases := []struct {
		name    string
		subject cutoffadmission.Subject
		above   bool
	}{
		{"repair name, no stored facts", cutoffadmission.Subject{ItemID: "defect-x", Rank: "zz"}, false},
		{"repair name, generated door, no kind", cutoffadmission.Subject{ItemID: "fixer-main-x", IntakeSource: definition.IntakeSourceGenerated, Rank: "zz"}, false},
		{"stored repair credential", cutoffadmission.Subject{ItemID: "defect-x", IntakeSource: definition.IntakeSourceGenerated, RepairKind: cutoffadmission.RepairDefect, Rank: "zz"}, true},
		{"express at or before the cutoff", cutoffadmission.Subject{ItemID: "item-e", Express: true, Rank: "r-00010"}, true},
		{"express after the cutoff", cutoffadmission.Subject{ItemID: "item-e", Express: true, Rank: "zz"}, false},
		{"ranked at the cutoff", cutoffadmission.Subject{ItemID: "item-r", Rank: "r-00010"}, true},
		{"ordinary item past the cutoff", cutoffadmission.Subject{ItemID: "item-p", Rank: "zz"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkinAboveCutoff(rank, tc.subject, ""); got != tc.above {
				t.Fatalf("checkinAboveCutoff(%+v) = %v, want %v", tc.subject, got, tc.above)
			}
		})
	}
}

// TestCheckinAboveCutoffMilestoneMembershipIsTheHeading pins that check-in keeps counting a
// milestone cutoff's members by the roadmap heading the cutoff names.
func TestCheckinAboveCutoffMilestoneMembershipIsTheHeading(t *testing.T) {
	ms := &heavy.MilestoneCutoff{Kind: "milestone", Milestone: "Milestone 2", Rank: "r-00080", Target: "Milestone 2"}
	subject := cutoffadmission.Subject{ItemID: "item-m", Rank: "zz"}
	if !checkinAboveCutoff(ms, subject, "Milestone 2") {
		t.Fatal("member of the cutoff's milestone is not above the cutoff")
	}
	if checkinAboveCutoff(ms, subject, "Milestone 3") {
		t.Fatal("non-member of the cutoff's milestone counted above the cutoff")
	}
	// The check-in agrees with the shared decision on the same facts.
	repair := cutoffadmission.Subject{ItemID: "defect-x", IntakeSource: definition.IntakeSourceGenerated, RepairKind: cutoffadmission.RepairDefect}
	if got, want := checkinAboveCutoff(ms, repair, "Milestone 3"), !cutoffadmission.Decide(ms, repair, false).Held; got != want {
		t.Fatalf("checkin repair past milestone = %v, shared decision says above = %v", got, want)
	}
}
