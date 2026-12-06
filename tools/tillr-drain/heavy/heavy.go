// Package heavy re-exports github.com/mschulkind-oss/tillr/heavy for existing tillr-drain callers.
package heavy

import "github.com/mschulkind-oss/tillr/heavy"

const (
	GreenRef               = heavy.GreenRef
	RunningLockFile        = heavy.RunningLockFile
	RunningFile            = heavy.RunningFile
	CheckWatermarksFile    = heavy.CheckWatermarksFile
	CheckWatermarksVersion = heavy.CheckWatermarksVersion
	ReleaseCutoffKey       = heavy.ReleaseCutoffKey
	ReleaseModeKey         = heavy.ReleaseModeKey
	RewritesDDL            = heavy.RewritesDDL
)

type (
	CheckDeclaration      = heavy.CheckDeclaration
	CheckWatermark        = heavy.CheckWatermark
	CheckWatermarkSummary = heavy.CheckWatermarkSummary
	CheckWatermarks       = heavy.CheckWatermarks
	DisabledTest          = heavy.DisabledTest
	GreenProof            = heavy.GreenProof
	HeavyCheck            = heavy.HeavyCheck
	HeavyOutcome          = heavy.HeavyOutcome
	HeavyRun              = heavy.HeavyRun
	HeavyRunning          = heavy.HeavyRunning
	HeavyStatus           = heavy.HeavyStatus
	Querier               = heavy.Querier
	ReleaseCutoff         = heavy.ReleaseCutoff
	ReleaseModeState      = heavy.ReleaseModeState
	RewriteAbsorbed       = heavy.RewriteAbsorbed
	WatermarkVerdict      = heavy.WatermarkVerdict
)

var (
	AdvanceWatermark            = heavy.AdvanceWatermark
	Directory                   = heavy.Directory
	EffectiveCheckReads         = heavy.EffectiveCheckReads
	GitCommandContext           = heavy.GitCommandContext
	GitEnv                      = heavy.GitEnv
	GitLayoutFast               = heavy.GitLayoutFast
	GitOutput                   = heavy.GitOutput
	Green                       = heavy.Green
	InList                      = heavy.InList
	Landings                    = heavy.Landings
	LatestRewrite               = heavy.LatestRewrite
	ParseReleaseModeBool        = heavy.ParseReleaseModeBool
	ProofAge                    = heavy.ProofAge
	ReadActiveHeavyDeclarations = heavy.ReadActiveHeavyDeclarations
	ReadCheckTiers              = heavy.ReadCheckTiers
	ReadCheckWatermarks         = heavy.ReadCheckWatermarks
	ReadReleaseMode             = heavy.ReadReleaseMode
	ReadReleaseModeFromReader   = heavy.ReadReleaseModeFromReader
	ReadStatus                  = heavy.ReadStatus
	ReadStatusForBranch         = heavy.ReadStatusForBranch
	ReadsCoverPath              = heavy.ReadsCoverPath
	ResolveCheckTier            = heavy.ResolveCheckTier
	RevParseFast                = heavy.RevParseFast
	RewriteAliases              = heavy.RewriteAliases
	RewriteResolve              = heavy.RewriteResolve
	RewriteUnmatched            = heavy.RewriteUnmatched
	ScopesOverlap               = heavy.ScopesOverlap
	UnprovedLine                = heavy.UnprovedLine
	WatermarkScopesOverlap      = heavy.WatermarkScopesOverlap
	WithGitEnv                  = heavy.WithGitEnv
)
