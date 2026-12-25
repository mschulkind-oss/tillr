package drain

import "github.com/mschulkind-oss/tillr-drain/internal/judgesettle"

// Type aliases to tools/tillr-drain/internal/judgesettle.
type (
	Candidate           = judgesettle.Candidate
	JudgeReceipt        = judgesettle.JudgeReceipt
	FlakeClaimEntry     = judgesettle.FlakeClaimEntry
	verifyFindingRecord = judgesettle.VerifyFindingRecord
	verifyFeedback      = judgesettle.VerifyFeedback
	pieceScopeEscape    = judgesettle.PieceScopeEscape
	trunkFixerHold      = judgesettle.TrunkFixerHold
	replayLaneRelease   = judgesettle.ReplayLaneRelease
)

// recordGatedBinding keeps the base and head a failed gate judged on candidate, before a
// trunk move changes them, so the verdict that gate wrote is still read against its pair.
func recordGatedBinding(candidate *Candidate) {
	candidate.GatedBinding = judgesettle.GatedPair{BaseSHA: candidate.BaseSHA, HeadSHA: candidate.HeadSHA}
}

// clearGatedBinding drops the gated pair when candidate is sent to another gate, so the next
// gate's evidence is the only evidence a refusal can read.
func clearGatedBinding(candidate *Candidate) {
	candidate.GatedBinding = judgesettle.GatedPair{}
}
