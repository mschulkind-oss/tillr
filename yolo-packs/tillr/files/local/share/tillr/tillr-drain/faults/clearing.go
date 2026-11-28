package faults

import "github.com/mschulkind-oss/tillr-drain/holdrules"

// DeclareClearingFact records what ends this hold: its reason's declared kind and, for
// check-and-commit, the commit the check must contain. The check IDs and the item are
// filled only when the raiser names them (ClearChecks, ClearItem); a kind with no
// target recorded is shown as such, never guessed. It changes no clearing behavior.
func (f *Hold) DeclareClearingFact() {
	kind := holdrules.ClearingFactFor(f.Reason)
	f.ClearKind = string(kind)
	if kind == holdrules.CheckAndCommit && f.ClearCommit == "" {
		f.ClearCommit = f.HeadSHA
	}
}
