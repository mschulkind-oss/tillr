package bgactors

import (
	"context"
	"io"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanic"
	"github.com/mschulkind-oss/tillr-drain/internal/worktreebudget"
	"github.com/mschulkind-oss/tillr/vantage"
)

type DirGCMark struct {
	Trunk, Green    string
	Seq, DiskBudget int64
	LaneWrites      uint64
	Fingerprint     uint64
	NextSweep       time.Time
	LastSweep       time.Time
	Valid           bool
}

type LaneChildrenMark struct {
	Seq       int64
	CheckedAt time.Time
}

// Slot tracks one background actor's wake channel, active state, optional test
// timer seam, and run counter.
type Slot struct {
	Wake   chan struct{}
	Active bool
	Timer  func(time.Duration) (<-chan time.Time, func())
	Runs   atomic.Int64
}

// Ensure initializes the buffered wake channel if nil.
func (s *Slot) Ensure() {
	if s.Wake == nil {
		s.Wake = make(chan struct{}, 1)
	}
}

// SweepMark is the state a completed trunk housekeeping sweep ran against. The
// store head is read before the sweep starts, so events appended during the sweep
// still count as changes for the next tick. Guarded by TrunkMu.
type SweepMark struct {
	Trunk, Green   string
	Seq            int64
	DataVersion    int64
	HasDataVersion bool
	StartedAt      time.Time
	Valid          bool
}

// GCSweepMark is the relevant store head and green ref of the last completed GC
// sweep. It is read before the sweep starts so events appended during a sweep
// trigger the next one. Guarded by GCMu.
type GCSweepMark struct {
	Trunk             string
	Green             string
	Seq               int64
	DataVersion       int64
	HasDataVersion    bool
	StartedAt         time.Time
	LaneWrites        uint64
	CollectedWorktree bool
	Valid             bool
}

// GCCollectionMark tracks the inputs to a completed worktree collection. Unlike
// lease maintenance, collection does not need a fallback sweep just for age.
// Guarded by GCMu.
type GCCollectionMark struct {
	Trunk      string
	Green      string
	Seq        int64
	LaneRoot   uint64
	LaneWrites uint64
	DiskBudget int64
	Valid      bool
}

// GCRefPruneMark records the idle store and Git inputs to a successful prune.
// Guarded by GCMu.
type GCRefPruneMark struct {
	Trunk, Green, Refs, Worktrees string
	Seq                           int64
	LaneWrites                    uint64
	Valid                         bool
}

// ClosedProbeOutcomes tracks which run endings the probe actor has recorded.
// A probe calls the recorder again around its subprocess, and backends can probe concurrently.
type ClosedProbeOutcomes struct {
	Mu  sync.Mutex
	Seq int64
}

// LandingSweepMark is the input frontier of a scan with no landable candidates.
// The landing coordinator owns it.
type LandingSweepMark struct {
	Trunk, Green, LostTrunk string
	Seq                     int64
	Valid                   bool
	// Recheck blocker predicates that can clear without an event or ref change.
	Blockers []func(context.Context) bool
}

// LandingCallSweepMark records the inputs that last reconciled pending landing
// calls: the newest landing decision, latest completed heavy proof, and trunk tip.
// Guarded by LandingCallMu.
type LandingCallSweepMark struct {
	ActionSeq     int64
	HeavyEndedSeq int64
	Trunk         string
	Valid         bool
}

// TrunkCache holds the trunk-proof actor's latest cached refs and unproved
// blocker state read by the pure scheduling pass without spawning git.
type TrunkCache struct {
	Tip         string
	Green       string
	UnprovedSet map[string]bool
	BlockBases  map[string]string
	// LandRevision identifies the [land] settings committed at LandRevisionTip. The two are
	// one fact: NoteTrunkLanding moves Tip without reading the new commit's settings.
	LandRevision    string
	LandRevisionTip string
	Valid           bool
}

// DocPrereqsCache holds the sync actor's latest cached document-sharing
// prerequisite results read by the pure scheduling pass without spawning git or
// Vantage.
type DocPrereqsCache struct {
	Unshared          map[string]bool
	RewriteHolds      map[string]string
	RewriteOwnerHolds map[string]string
	Valid             bool
}

// State groups all loop-free background actor state, caches, and internal
// locks so drain.Loop holds one field without adding direct mutexes to Loop.
type State struct {
	Active   atomic.Bool
	PassWake chan struct{}

	Sync              Slot
	TrunkProof        Slot
	GC                Slot
	lastDirGCUnixNano atomic.Int64
	DirGCMu           sync.Mutex
	DirGC             DirGCMark // guarded by DirGCMu

	LaneChildrenMu sync.Mutex
	LaneChildren   LaneChildrenMark // guarded by LaneChildrenMu
	CIWatch        Slot
	LiveRun        Slot
	ClosedProbe    Slot
	BugClassAudit  Slot // compatibility slot; the unified whale-duty actor owns it.
	CodeAudit      Slot
	codeAuditRun   atomic.Value // string: run ID of the detached auditor, "" when idle
	ReadFaceTiming ReadFaceTimingState

	ciWatchCancelMu sync.Mutex
	ciWatchCancel   context.CancelFunc

	liveRunCancelMu sync.Mutex
	liveRunCancel   context.CancelFunc

	// PassMu serializes scheduling-pass assignment WriteTx (D-SN1).
	PassMu        sync.Mutex
	SyncMu        sync.Mutex
	TrunkMu       sync.Mutex
	GCMu          sync.Mutex
	LandingCallMu sync.Mutex
	// LandSettleMu keeps background document sync (runSyncStep) from mutating
	// item criteria or state between a trunk landing commit (Steps.Land) and
	// completeItem/recordLandedJudge settling that candidate's verdict and state.
	LandSettleMu sync.RWMutex

	cacheMu      sync.RWMutex
	trunkCache   TrunkCache
	wtSnap       *worktreebudget.Snapshot
	commentReady map[string]bool
	docPrereqs   DocPrereqsCache
	lastIndex    IndexSnapshot
	refreshing   bool
	refreshSince time.Time

	// CompactionActive is the single-flight guard for the background compaction drain step.
	CompactionActive atomic.Bool

	// PassSignals counts facts that land while a pass plans (an examination ending), so a pass can tell that a fact it did not plan
	// against arrived while it planned (an examination finished and raised a conflict).
	PassSignals atomic.Int64

	DocsGen  atomic.Int64
	TrunkGen atomic.Int64
	GCGen    atomic.Int64

	// DocsDirty is set by a document-originated sync wake (a watched file or a
	// docs.changed notification). The sync actor consumes it and always runs,
	// because a file edit leaves no store event or trunk move to compare.
	DocsDirty atomic.Bool

	// syncInputsMu guards syncInputs, the actionable store head and trunk tip that
	// the last completed sync step read.
	syncInputsMu sync.Mutex
	syncInputs   SyncInputs

	// docsWatcherMu guards the successful projection mark for updateDocsWatcherDirs.
	docsWatcherMu     sync.Mutex
	docsWatcherInputs DocsWatcherInputs

	// TrunkSweep and GCSweep mark the last completed housekeeping sweeps.
	TrunkSweep       SweepMark
	GCSweep          GCSweepMark
	GCRefPrune       GCRefPruneMark
	GCCollection     GCCollectionMark
	GCLaneWrites     atomic.Uint64
	LandingCallSweep LandingCallSweepMark
	LandingScans     atomic.Int64
	// FallbackReplanUnixNano marks the last full plan triggered by a fallback timer.
	// It bounds suppression when notifications or frontier snapshots are incomplete.
	FallbackReplanUnixNano atomic.Int64
	EarlyCuts              EarlyCutCoordinator
	Mechanic               mechanic.Pool
}

// Ensure initializes the pass wake channel and every actor slot's wake channel.
func (s *State) Ensure() {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.PassWake == nil {
		s.PassWake = make(chan struct{}, 1)
	}
	s.Sync.Ensure()
	s.TrunkProof.Ensure()
	s.GC.Ensure()
	s.CIWatch.Ensure()
	s.LiveRun.Ensure()
	s.ClosedProbe.Ensure()
	s.BugClassAudit.Ensure()
	s.CodeAudit.Ensure()
	s.ReadFaceTiming.Slot.Ensure()
}

// ReadFaceTimingState holds the read-face timing actor's slot and optional test overrides.
type ReadFaceTimingState struct {
	Slot          Slot
	Faces         []string
	InitialDelay  time.Duration
	CycleInterval time.Duration
	Ceiling       time.Duration
	Executable    func() (string, error)
	Stderr        io.Writer
	OnSample      func(face string)
}

// PassWakeChan returns the pass wake channel, initializing it if needed.
func (s *State) PassWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.PassWake
	s.cacheMu.RUnlock()
	return ch
}

// SignalPass wakes the scheduling pass.
func (s *State) SignalPass() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.PassWake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// SignalSync wakes the document/comment sync actor.
func (s *State) SignalSync() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.Sync.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// SyncInputs records the planner inputs a completed sync step read.
type SyncInputs struct {
	Known     bool
	ActionSeq int64
	Trunk     string
}

// DocsWatcherInputs records the store inputs of the last successful
// updateDocsWatcherDirs projection. It is kept out of Loop for TestArchitecture.
type DocsWatcherInputs struct {
	Known        bool
	DataVersion  int64
	ItemEventSeq int64
}

// SetSyncInputs records the inputs of a completed sync step.
func (s *State) SetSyncInputs(in SyncInputs) {
	s.syncInputsMu.Lock()
	s.syncInputs = in
	s.syncInputsMu.Unlock()
}

// SyncInputsSnapshot returns the inputs recorded by the last completed sync step.
func (s *State) SyncInputsSnapshot() SyncInputs {
	s.syncInputsMu.Lock()
	defer s.syncInputsMu.Unlock()
	return s.syncInputs
}

// SetDocsWatcherInputs records a successful docs-watcher projection mark.
func (s *State) SetDocsWatcherInputs(in DocsWatcherInputs) {
	s.docsWatcherMu.Lock()
	s.docsWatcherInputs = in
	s.docsWatcherMu.Unlock()
}

// DocsWatcherInputsSnapshot returns the last successful watcher projection.
func (s *State) DocsWatcherInputsSnapshot() DocsWatcherInputs {
	s.docsWatcherMu.Lock()
	defer s.docsWatcherMu.Unlock()
	return s.docsWatcherInputs
}

// SignalDocsSync marks a document change and wakes the sync actor, which must
// then run rather than skip on unchanged store and trunk inputs.
func (s *State) SignalDocsSync() {
	s.DocsDirty.Store(true)
	s.SignalSync()
}

// SignalTrunkProof wakes the trunk-proof actor.
func (s *State) SignalTrunkProof() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.TrunkProof.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// SignalGC wakes the lease/ref/worktree collection actor.
func (s *State) SignalGC() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.GC.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// SignalCIWatch wakes the hosted CI watch actor.
func (s *State) SignalCIWatch() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.CIWatch.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// CIWatchWakeChan returns the hosted CI watch actor's wake channel.
func (s *State) CIWatchWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.CIWatch.Wake
	s.cacheMu.RUnlock()
	return ch
}

// SignalWhaleDuty wakes the unified scheduler actor from any durable duty fact.
func (s *State) SignalWhaleDuty() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.BugClassAudit.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// SignalBugClassAudit preserves the landing-specific compatibility wake.
func (s *State) SignalBugClassAudit() { s.SignalWhaleDuty() }

// WhaleDutyWakeChan returns the unified scheduler actor's wake channel.
func (s *State) WhaleDutyWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.BugClassAudit.Wake
	s.cacheMu.RUnlock()
	return ch
}

// BugClassAuditWakeChan preserves existing actor-test and landing wiring.
func (s *State) BugClassAuditWakeChan() <-chan struct{} { return s.WhaleDutyWakeChan() }

// SignalCodeAudit wakes the detached code-audit actor after a trunk landing.
func (s *State) SignalCodeAudit() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.CodeAudit.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// CodeAuditWakeChan returns the detached code-audit actor's wake channel.
func (s *State) CodeAuditWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.CodeAudit.Wake
	s.cacheMu.RUnlock()
	return ch
}

// SetCodeAuditRun records the auditor run this loop is waiting on, or "" for none.
func (s *State) SetCodeAuditRun(runID string) { s.codeAuditRun.Store(runID) }

// IsCodeAuditRun reports whether runID is the auditor run this loop is waiting on.
func (s *State) IsCodeAuditRun(runID string) bool {
	active, _ := s.codeAuditRun.Load().(string)
	return runID != "" && runID == active
}

// SetCIWatchCancel registers the cancel function for the active CI watch actor.
func (s *State) SetCIWatchCancel(cancel context.CancelFunc) {
	s.ciWatchCancelMu.Lock()
	s.ciWatchCancel = cancel
	s.ciWatchCancelMu.Unlock()
}

// CancelCIWatch cancels any in-flight CI watch actor and its probes immediately.
func (s *State) CancelCIWatch() {
	s.ciWatchCancelMu.Lock()
	cancel := s.ciWatchCancel
	s.ciWatchCancel = nil
	s.ciWatchCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// SignalClosedProbe wakes the closed-backend probe actor.
func (s *State) SignalClosedProbe() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.ClosedProbe.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// ClosedProbeWakeChan returns the closed-backend probe actor's wake channel.
func (s *State) ClosedProbeWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.ClosedProbe.Wake
	s.cacheMu.RUnlock()
	return ch
}

// SignalLiveRun wakes the live-run coordinator actor.
func (s *State) SignalLiveRun() {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.LiveRun.Wake
	s.cacheMu.RUnlock()
	gateland.SignalWake(ch)
}

// LiveRunWakeChan returns the live-run coordinator actor's wake channel.
func (s *State) LiveRunWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.LiveRun.Wake
	s.cacheMu.RUnlock()
	return ch
}

// SetLiveRunCancel registers the cancel function for the active live-run actor.
func (s *State) SetLiveRunCancel(cancel context.CancelFunc) {
	s.liveRunCancelMu.Lock()
	s.liveRunCancel = cancel
	s.liveRunCancelMu.Unlock()
}

// CancelLiveRun cancels any in-flight live-run actor immediately.
func (s *State) CancelLiveRun() {
	s.liveRunCancelMu.Lock()
	cancel := s.liveRunCancel
	s.liveRunCancel = nil
	s.liveRunCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// SyncWakeChan returns the sync actor's wake channel.
func (s *State) SyncWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.Sync.Wake
	s.cacheMu.RUnlock()
	return ch
}

// TrunkProofWakeChan returns the trunk-proof actor's wake channel.
func (s *State) TrunkProofWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.TrunkProof.Wake
	s.cacheMu.RUnlock()
	return ch
}

// GCWakeChan returns the gc actor's wake channel.
func (s *State) GCWakeChan() <-chan struct{} {
	s.Ensure()
	s.cacheMu.RLock()
	ch := s.GC.Wake
	s.cacheMu.RUnlock()
	return ch
}

// CachedTrunk returns a copy of the cached trunk state.
func (s *State) CachedTrunk() TrunkCache {
	s.cacheMu.RLock()
	c := s.trunkCache
	s.cacheMu.RUnlock()
	return c
}

// CachedTrunkTip returns the cached trunk tip SHA.
func (s *State) CachedTrunkTip() string {
	s.cacheMu.RLock()
	tip := s.trunkCache.Tip
	s.cacheMu.RUnlock()
	return tip
}

// CachedTrunkAndGreen returns cached tip, green, and validity.
func (s *State) CachedTrunkAndGreen() (string, string, bool) {
	s.cacheMu.RLock()
	c := s.trunkCache
	s.cacheMu.RUnlock()
	return c.Tip, c.Green, c.Valid
}

// SetCachedTrunk updates the cached trunk state and reports whether anything
// changed, incrementing TrunkGen on change.
func (s *State) SetCachedTrunk(next TrunkCache) bool {
	s.cacheMu.Lock()
	prev := s.trunkCache
	changed := !prev.Valid || prev.Tip != next.Tip || prev.Green != next.Green ||
		!maps.Equal(prev.UnprovedSet, next.UnprovedSet) ||
		!maps.Equal(prev.BlockBases, next.BlockBases) ||
		prev.LandRevision != next.LandRevision || prev.LandRevisionTip != next.LandRevisionTip
	s.trunkCache = TrunkCache{
		Tip:             next.Tip,
		Green:           next.Green,
		UnprovedSet:     maps.Clone(next.UnprovedSet),
		BlockBases:      maps.Clone(next.BlockBases),
		LandRevision:    next.LandRevision,
		LandRevisionTip: next.LandRevisionTip,
		Valid:           next.Valid,
	}
	s.cacheMu.Unlock()
	if changed {
		s.TrunkGen.Add(1)
	}
	return changed
}

// NoteTrunkLanding records a newly landed trunk commit in the cached trunk
// snapshot so pure scheduling passes immediately treat it as unproved until
// the trunk-proof actor completes its next refresh.
func (s *State) NoteTrunkLanding(sha string) {
	if sha == "" {
		return
	}
	s.cacheMu.Lock()
	if s.trunkCache.Valid {
		s.trunkCache.Tip = sha
		if s.trunkCache.Green != "" && s.trunkCache.Green != sha {
			if s.trunkCache.UnprovedSet == nil {
				s.trunkCache.UnprovedSet = map[string]bool{sha: true}
			} else {
				s.trunkCache.UnprovedSet[sha] = true
			}
		}
		s.TrunkGen.Add(1)
	}
	s.cacheMu.Unlock()
}

// CachedWorktreeSnapshot returns a copy of the cached worktree budget snapshot,
// or nil if not yet populated.
func (s *State) CachedWorktreeSnapshot() *worktreebudget.Snapshot {
	s.cacheMu.RLock()
	snap := s.wtSnap
	s.cacheMu.RUnlock()
	if snap == nil {
		return nil
	}
	cp := *snap
	return &cp
}

// SetCachedWorktreeSnapshot stores a copy of the latest worktree budget snapshot.
func (s *State) SetCachedWorktreeSnapshot(snap worktreebudget.Snapshot) {
	cp := snap
	s.cacheMu.Lock()
	s.wtSnap = &cp
	s.cacheMu.Unlock()
}

// CachedCommentReady returns a cloned map of comment item readiness.
func (s *State) CachedCommentReady() map[string]bool {
	s.cacheMu.RLock()
	m := maps.Clone(s.commentReady)
	s.cacheMu.RUnlock()
	return m
}

// SetCachedCommentReady updates the comment readiness map and reports whether it changed.
func (s *State) SetCachedCommentReady(ready map[string]bool) bool {
	s.cacheMu.Lock()
	changed := !maps.Equal(s.commentReady, ready)
	s.commentReady = maps.Clone(ready)
	s.cacheMu.Unlock()
	return changed
}

// CachedDocPrereqs returns a cloned copy of the cached document prerequisites,
// or nil if not yet populated.
func (s *State) CachedDocPrereqs() *DocPrereqsCache {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	if !s.docPrereqs.Valid {
		return nil
	}
	return &DocPrereqsCache{
		Unshared:          maps.Clone(s.docPrereqs.Unshared),
		RewriteHolds:      maps.Clone(s.docPrereqs.RewriteHolds),
		RewriteOwnerHolds: maps.Clone(s.docPrereqs.RewriteOwnerHolds),
		Valid:             true,
	}
}

// SetCachedDocPrereqs updates the cached document prerequisites and reports whether they changed.
func (s *State) SetCachedDocPrereqs(next DocPrereqsCache) bool {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	prev := s.docPrereqs
	if prev.Valid == next.Valid &&
		maps.Equal(prev.Unshared, next.Unshared) &&
		maps.Equal(prev.RewriteHolds, next.RewriteHolds) &&
		maps.Equal(prev.RewriteOwnerHolds, next.RewriteOwnerHolds) {
		return false
	}
	s.docPrereqs = DocPrereqsCache{
		Unshared:          maps.Clone(next.Unshared),
		RewriteHolds:      maps.Clone(next.RewriteHolds),
		RewriteOwnerHolds: maps.Clone(next.RewriteOwnerHolds),
		Valid:             next.Valid,
	}
	return true
}

// CachedVantageQuestions returns the last good Vantage question index, or nil.
func (s *State) CachedVantageQuestions() *vantage.VantageQuestions {
	snap, _ := s.LastGoodIndex()
	return snap.Questions
}

// ShouldRunDirGC reports whether at least interval has elapsed since the last
// periodic detached-slot recovery and, if so, claims the window atomically.
func (s *State) ShouldRunDirGC(now time.Time, interval time.Duration) bool {
	if interval <= 0 {
		return true
	}
	nowNano := now.UTC().UnixNano()
	prev := s.lastDirGCUnixNano.Load()
	if prev > 0 && nowNano-prev < interval.Nanoseconds() {
		return false
	}
	return s.lastDirGCUnixNano.CompareAndSwap(prev, nowNano)
}
