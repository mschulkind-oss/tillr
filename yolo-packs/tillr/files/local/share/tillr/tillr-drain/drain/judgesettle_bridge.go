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
