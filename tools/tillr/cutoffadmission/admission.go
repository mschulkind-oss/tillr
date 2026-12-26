// Package admission decides whether an item may run past a milestone cutoff. Every
// reader of a cutoff (the planner, the claim transaction, check-in, the status line, the
// drain pass and why) calls Decide, so the same stored facts give the same answer.
//
// An item is decided from what tillr recorded about it: its stored intake_source and
// repair_kind, and whether it is marked express. Its ID never admits it. A name such as
// defect-… grants nothing on its own (docs/design/typed-admission-and-milestone-identity.md,
// Section 2).
package cutoffadmission

import (
	"fmt"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/heavy"
)

// Credential names the stored fact that let an item run past a cutoff.
const (
	// CredentialRepair: the loop filed the item as a repair of a known kind.
	CredentialRepair = "repair"
	// CredentialExpress: an operator marked the item express at or before the cutoff's rank.
	CredentialExpress = "express"
)

// Repair kinds are the closed list of repairs the loop files. Only the loop's filing code
// writes one (into items.repair_kind), and only alongside intake_source generated.
const (
	RepairTrunkFixer   = "trunk-fixer"
	RepairDefect       = "defect"
	RepairFlakyCheck   = "flaky-check"
	RepairSlowCheck    = "slow-check"
	RepairHeavyCheck   = "heavy-check"
	RepairRemoteSync   = "remote-sync"
	RepairDisabledTest = "disabled-test"
)

// repairPrefixes maps each repair kind to the ID prefix the loop gives its items. The
// prefix is used to name the kind at upgrade, once, for items the loop recorded as filed;
// it is never read at admission.
var repairPrefixes = []struct {
	kind   string
	prefix string
}{
	{RepairTrunkFixer, "fixer-main-"},
	{RepairDefect, "defect-"},
	{RepairFlakyCheck, "flaky-"},
	{RepairSlowCheck, "slow-check-"},
	{RepairHeavyCheck, "heavy-repair-"},
	{RepairRemoteSync, "sync-remote-"},
	{RepairDisabledTest, "repair-disabled-"},
}

// ValidRepairKind reports whether kind is one of the closed repair kinds.
func ValidRepairKind(kind string) bool {
	for _, r := range repairPrefixes {
		if r.kind == kind {
			return true
		}
	}
	return false
}

// RepairKindPrefixes lists each repair kind with the ID prefix the loop names its items by.
func RepairKindPrefixes() map[string]string {
	out := make(map[string]string, len(repairPrefixes))
	for _, r := range repairPrefixes {
		out[r.kind] = r.prefix
	}
	return out
}

// Subject is one item's stored facts. IntakeSource and RepairKind are the stored columns,
// never a value derived from the item's ID.
type Subject struct {
	ItemID       string
	IntakeSource string
	RepairKind   string
	Express      bool
	Rank         string
}

// Verdict is the answer for one item against one cutoff.
type Verdict struct {
	// Held is true when the item may not run past the cutoff.
	Held bool
	// Inside is true when the item sits inside the cutoff and needs no credential.
	Inside bool
	// Credential is CredentialRepair or CredentialExpress when the item runs past the
	// cutoff on a stored credential.
	Credential string
	// Missing says why a held item holds no credential, quoting the stored value that
	// failed. It is empty for ordinary work and for an admitted item.
	Missing string
}

// Decide answers whether subject may run past cutoff. admitted is the answer of the
// caller's milestone membership for a milestone cutoff (position in the roadmap, plus its
// prerequisites); it is ignored for other kinds. A nil cutoff, or one with no rank, holds
// nothing.
func Decide(cutoff *heavy.MilestoneCutoff, subject Subject, admitted bool) Verdict {
	if cutoff == nil || cutoff.Rank == "" {
		return Verdict{Inside: true}
	}
	if cutoff.Kind == "item" && cutoff.ItemID != "" && subject.ItemID == cutoff.ItemID {
		return Verdict{Inside: true}
	}
	if cutoff.Kind == "milestone" {
		if admitted {
			return Verdict{Inside: true}
		}
	} else if subject.Rank != "" && subject.Rank <= cutoff.Rank {
		return Verdict{Inside: true}
	}
	if subject.IntakeSource == definition.IntakeSourceGenerated && ValidRepairKind(subject.RepairKind) {
		return Verdict{Credential: CredentialRepair}
	}
	if subject.Express && (subject.Rank == "" || subject.Rank <= cutoff.Rank) {
		return Verdict{Credential: CredentialExpress}
	}
	return Verdict{Held: true, Missing: missingCredential(subject)}
}

// missingCredential names the stored fact that failed the repair credential, or "" when
// the item is ordinary work.
func missingCredential(s Subject) string {
	switch {
	case s.RepairKind != "" && !ValidRepairKind(s.RepairKind):
		return fmt.Sprintf("repair kind %q is not a known repair kind", s.RepairKind)
	case s.RepairKind != "" && s.IntakeSource != definition.IntakeSourceGenerated:
		return fmt.Sprintf("repair kind %q needs intake_source %q, not %q", s.RepairKind, definition.IntakeSourceGenerated, s.IntakeSource)
	case s.IntakeSource == definition.IntakeSourceGenerated && s.RepairKind == "":
		return "intake_source is generated but no repair kind is stored"
	case s.IntakeSource == "":
		return "no intake_source is stored"
	}
	return ""
}
