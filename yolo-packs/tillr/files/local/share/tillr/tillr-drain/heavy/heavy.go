// Package heavy re-exports github.com/mschulkind-oss/tillr/heavy for existing tillr-drain callers.
package heavy

import (
	"context"
	"strings"

	"github.com/mschulkind-oss/tillr/heavy"
)

const (
	GreenRef               = heavy.GreenRef
	RunningLockFile        = heavy.RunningLockFile
	RunningFile            = heavy.RunningFile
	CheckWatermarksFile    = heavy.CheckWatermarksFile
	CheckWatermarksVersion = heavy.CheckWatermarksVersion
	ReleaseCutoffKey       = heavy.ReleaseCutoffKey
	ReleaseModeKey         = heavy.ReleaseModeKey
	RewritesDDL            = heavy.RewritesDDL

	StateUnjudged          = heavy.StateUnjudged
	StateRunning           = heavy.StateRunning
	StateGreen             = heavy.StateGreen
	StateRed               = heavy.StateRed
	StateUnknown           = heavy.StateUnknown
	StateSuperseded        = heavy.StateSuperseded
	StateFaulted           = heavy.StateFaulted
	StateWmUnknown         = heavy.StateWmUnknown
	StateWmGreen           = heavy.StateWmGreen
	StateWmRed             = heavy.StateWmRed
	StateGreenRefAbsent    = heavy.StateGreenRefAbsent
	StateGreenRefBehind    = heavy.StateGreenRefBehind
	StateGreenRefAtTip     = heavy.StateGreenRefAtTip
	StateGreenRefRewritten = heavy.StateGreenRefRewritten
	StateReleaseInactive   = heavy.StateReleaseInactive
	StateReleaseActive     = heavy.StateReleaseActive
	StateRetired           = heavy.StateRetired

	EventBeginProof              = heavy.EventBeginProof
	EventFinishProof             = heavy.EventFinishProof
	EventProjectStatus           = heavy.EventProjectStatus
	EventAdvanceWatermark        = heavy.EventAdvanceWatermark
	EventEvaluateGreenRef        = heavy.EventEvaluateGreenRef
	EventAdvanceGreenRef         = heavy.EventAdvanceGreenRef
	EventSetReleaseMode          = heavy.EventSetReleaseMode
	EventClearReleaseModeOnGreen = heavy.EventClearReleaseModeOnGreen
	EventEvaluateReleaseGate     = heavy.EventEvaluateReleaseGate
	EventRetireLifecycle         = heavy.EventRetireLifecycle
)

type (
	AdvanceGreenRefInput          = heavy.AdvanceGreenRefInput
	AdvanceGreenRefOutput         = heavy.AdvanceGreenRefOutput
	AdvanceWatermarkInput         = heavy.AdvanceWatermarkInput
	AdvanceWatermarkOutput        = heavy.AdvanceWatermarkOutput
	BeginProofInput               = heavy.BeginProofInput
	BeginProofOutput              = heavy.BeginProofOutput
	CheckDeclaration              = heavy.CheckDeclaration
	CheckWatermark                = heavy.CheckWatermark
	CheckWatermarkSummary         = heavy.CheckWatermarkSummary
	CheckWatermarks               = heavy.CheckWatermarks
	ClearReleaseModeOnGreenInput  = heavy.ClearReleaseModeOnGreenInput
	ClearReleaseModeOnGreenOutput = heavy.ClearReleaseModeOnGreenOutput
	DefaultHandlers               = heavy.DefaultHandlers
	DisabledTest                  = heavy.DisabledTest
	EvaluateGreenRefInput         = heavy.EvaluateGreenRefInput
	EvaluateGreenRefOutput        = heavy.EvaluateGreenRefOutput
	EvaluateReleaseGateInput      = heavy.EvaluateReleaseGateInput
	EvaluateReleaseGateOutput     = heavy.EvaluateReleaseGateOutput
	Event                         = heavy.Event
	FinishProofInput              = heavy.FinishProofInput
	FinishProofOutput             = heavy.FinishProofOutput
	GreenProof                    = heavy.GreenProof
	Handlers                      = heavy.Handlers
	HeavyCheck                    = heavy.HeavyCheck
	HeavyOutcome                  = heavy.HeavyOutcome
	HeavyRun                      = heavy.HeavyRun
	HeavyRunning                  = heavy.HeavyRunning
	HeavyStatus                   = heavy.HeavyStatus
	ProjectStatusInput            = heavy.ProjectStatusInput
	ProjectStatusOutput           = heavy.ProjectStatusOutput
	Querier                       = heavy.Querier
	ReleaseCutoff                 = heavy.ReleaseCutoff
	ReleaseModeState              = heavy.ReleaseModeState
	RetireLifecycleInput          = heavy.RetireLifecycleInput
	RetireLifecycleOutput         = heavy.RetireLifecycleOutput
	RewriteAbsorbed               = heavy.RewriteAbsorbed
	SetReleaseModeInput           = heavy.SetReleaseModeInput
	SetReleaseModeOutput          = heavy.SetReleaseModeOutput
	State                         = heavy.State
	TransitionResult              = heavy.TransitionResult
	WatermarkVerdict              = heavy.WatermarkVerdict
)

var (
	AdvanceWatermark              = heavy.AdvanceWatermark
	Directory                     = heavy.Directory
	EffectiveCheckReads           = heavy.EffectiveCheckReads
	EvaluateReleaseGate           = heavy.EvaluateReleaseGate
	GitCommandContext             = heavy.GitCommandContext
	GitEnv                        = heavy.GitEnv
	GitLayoutFast                 = heavy.GitLayoutFast
	GitOutput                     = heavy.GitOutput
	Green                         = heavy.Green
	GreenRefStateForCommit        = heavy.GreenRefStateForCommit
	InList                        = heavy.InList
	Landings                      = heavy.Landings
	LatestRewrite                 = heavy.LatestRewrite
	ParseReleaseModeBool          = heavy.ParseReleaseModeBool
	ProofAge                      = heavy.ProofAge
	ReadActiveHeavyDeclarations   = heavy.ReadActiveHeavyDeclarations
	ReadCheckTiers                = heavy.ReadCheckTiers
	ReadCheckWatermarks           = heavy.ReadCheckWatermarks
	ReadReleaseMode               = heavy.ReadReleaseMode
	ReadReleaseModeFromReader     = heavy.ReadReleaseModeFromReader
	ReadStatus                    = heavy.ReadStatus
	ReadStatusForBranch           = heavy.ReadStatusForBranch
	ReadsCoverPath                = heavy.ReadsCoverPath
	ReleaseModeStateForEnabled    = heavy.ReleaseModeStateForEnabled
	ResolveCheckTier              = heavy.ResolveCheckTier
	RevParseFast                  = heavy.RevParseFast
	RewriteAliases                = heavy.RewriteAliases
	RewriteResolve                = heavy.RewriteResolve
	RewriteUnmatched              = heavy.RewriteUnmatched
	ScopesOverlap                 = heavy.ScopesOverlap
	ShouldClearReleaseModeOnGreen = heavy.ShouldClearReleaseModeOnGreen
	Step                          = heavy.Step
	TransitionReleaseMode         = heavy.TransitionReleaseMode
	UnprovedLine                  = heavy.UnprovedLine
	WatermarkScopesOverlap        = heavy.WatermarkScopesOverlap
	WatermarkStateForStatus       = heavy.WatermarkStateForStatus
	WithGitEnv                    = heavy.WithGitEnv
)

// DisableTrailer marks the commit that lists the tests a trunk proof disabled.
const DisableTrailer = "Tillr-Disabled-By"

// IsTrunkProofDisableCommit reports whether sha carries the DisableTrailer
// ("Tillr-Disabled-By") with a "trunk-proof" value, identifying an automated
// trunk-proof quarantine commit.
func IsTrunkProofDisableCommit(ctx context.Context, root, sha string) (bool, error) {
	sha = strings.TrimSpace(sha)
	if root == "" || sha == "" {
		return false, nil
	}
	out, err := GitOutput(ctx, root, "log", "-1", "--format=%(trailers:key="+DisableTrailer+",valueonly)", sha)
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "trunk-proof" || strings.HasPrefix(line, "trunk-proof ") {
			return true, nil
		}
	}
	return false, nil
}
