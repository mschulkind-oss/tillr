package drain

import (
	"context"

	"github.com/mschulkind-oss/tillr-drain/internal/trunkland"
)

// Constants and values re-exported from tools/tillr-drain/internal/trunkland.
const (
	TrunkFixerRank         = trunkland.TrunkFixerRank
	TrunkFixerSeat         = trunkland.TrunkFixerSeat
	RefusalTrunkAlreadyRed = trunkland.RefusalTrunkAlreadyRed
	TrunkFixerIDLength     = trunkland.TrunkFixerIDLength
	RollingEveryLandings   = trunkland.RollingEveryLandings
	RollingEvery           = trunkland.RollingEvery
	FixerFenceWidenedKind  = trunkland.FixerFenceWidenedKind
)

var GateCodePaths = trunkland.GateCodePaths

func TrunkFixerID(sha string) string         { return trunkland.TrunkFixerID(sha) }
func TrunkFixerSHA(itemID string) string     { return trunkland.TrunkFixerSHA(itemID) }
func GateCode(path string) bool              { return trunkland.GateCode(path) }
func gateCodeWith(p string, g []string) bool { return trunkland.GateCodeWith(p, g) }

func TrunkFixerFence(suspect, watches []string) []string {
	return trunkland.TrunkFixerFence(suspect, watches)
}

func TrunkFixerFenceWithGate(suspect, watches, gatePaths []string) []string {
	return trunkland.TrunkFixerFenceWithGate(suspect, watches, gatePaths)
}

func trunkFixerPaths(suspect, watches []string) ([]string, []string) {
	return trunkland.TrunkFixerPaths(suspect, watches)
}

func trunkFixerPathsWithGate(suspect, watches, gatePaths []string) ([]string, []string) {
	return trunkland.TrunkFixerPathsWithGate(suspect, watches, gatePaths)
}

func CheckWatches(watches map[string][]string, checks []string) []string {
	return trunkland.CheckWatches(watches, checks)
}

func joinCheckLogs(base, tip map[string]string) map[string]string {
	return trunkland.JoinCheckLogs(base, tip)
}

func allIn(want, have []string) bool { return trunkland.AllIn(want, have) }

func openTrunkRedNotice(ctx context.Context, storePath string) (string, error) {
	return trunkland.OpenTrunkRedNotice(ctx, storePath)
}

func preferReplayCheckLogs(base, replay map[string]string) map[string]string {
	return trunkland.PreferReplayCheckLogs(base, replay)
}

func intersectingRedPaths(red []string, reads map[string][]string, changed []string) []string {
	return trunkland.IntersectingRedPaths(red, reads, changed)
}

func effectiveReads(check string, reads map[string][]string) []string {
	return trunkland.EffectiveReads(check, reads)
}

func readsCoverPath(reads []string, path string) bool { return trunkland.ReadsCoverPath(reads, path) }

func containsString(list []string, want string) bool { return trunkland.ContainsString(list, want) }
