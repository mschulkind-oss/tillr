package drain

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/checkloop"
	domainpolicy "github.com/mschulkind-oss/tillr-drain/internal/domainpolicy"
	"github.com/mschulkind-oss/tillr-drain/internal/holdlifecycle"
	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runrecovery"
	"github.com/mschulkind-oss/tillr-run/run"
	tillrpolicy "github.com/mschulkind-oss/tillr/domainpolicy"
	"github.com/mschulkind-oss/tillr/store"
)

// Type aliases to tools/tillr-drain/internal/policy.
type (
	Backend                   = policy.Backend
	Policy                    = policy.Policy
	PolicyState               = policy.PolicyState
	SeatProfileSelection      = policy.SeatProfileSelection
	LowerPolicySelection      = policy.LowerPolicySelection
	SkippedProfileQuota       = policy.SkippedProfileQuota
	StartOption               = policy.StartOption
	policyChange              = policy.PolicyChange
	seatEscalation            = policy.SeatEscalation
	dispatchDecline           = policy.DispatchDecline
	seatWait                  = policy.SeatWait
	QuotaWindow               = policy.QuotaWindow
	QuotaStatus               = policy.QuotaStatus
	AttemptClass              = policy.AttemptClass
	priorRun                  = policy.PriorRun
	backendOutcome            = policy.BackendOutcome
	backendOutcomesState      = policy.BackendOutcomesState
	BackendMove               = policy.BackendMove
	seatDispatchConflictError = policy.SeatDispatchConflictError
)

// Constants re-exported from tools/tillr-drain/internal/policy.
const (
	invalidPolicySeatName    = policy.InvalidPolicySeatName
	defaultSeatDeclaration   = policy.DefaultSeatDeclaration
	SeatEscalatedKind        = policy.SeatEscalatedKind
	backendQuotaReopenedKind = policy.BackendQuotaReopenedKind
	dispatchDeclinedKind     = policy.DispatchDeclinedKind
	BackendMovedKind         = policy.BackendMovedKind
	QuotaProbeInterval       = policy.QuotaProbeInterval
	backendQuotaDDL          = policy.BackendQuotaDDL
	quotaUpdatedKind         = policy.QuotaUpdatedKind
	AttemptInterrupted       = policy.AttemptInterrupted
	AttemptInfrastructure    = policy.AttemptInfrastructure
	AttemptRefused           = policy.AttemptRefused
	AttemptAnswered          = policy.AttemptAnswered
	AttemptUnjudged          = policy.AttemptUnjudged
	AttemptRepeating         = policy.AttemptRepeating
	adapterRefusedExit       = policy.AdapterRefusedExit
	adapterWallExit          = policy.AdapterWallExit
	ReportFooter             = policy.ReportFooter
	backendOutcomeKind       = policy.BackendOutcomeKind
	backendProbeKind         = policy.BackendProbeKind
)

// Variables re-exported from tools/tillr-drain/internal/policy.
var (
	errSeatWindowClosed       = policy.ErrSeatWindowClosed
	backendOutcomesReads      = &policy.BackendOutcomesReads
	backendOutcomesUnderWrite = &policy.BackendOutcomesUnderWrite
	backendOutcomeUnmarshals  = &policy.BackendOutcomeUnmarshals
)

// Forwarding wrappers for policy.go and policy_reload.go.
func resolveAdapterPath(root, adapter string) (string, error) {
	return policy.ResolveAdapterPath(root, adapter)
}
func checkAdapterCompaction(root, adapter string) error {
	return policy.CheckAdapterCompaction(root, adapter)
}
func backendNames(backends map[string]Backend) []string {
	return policy.BackendNames(backends)
}
func LoadPolicy(ref string) (*Policy, error) { return policy.LoadPolicy(ref) }
func LoadPolicyAt(root, ref string) (*Policy, error) {
	return policy.LoadPolicyAt(root, ref)
}
func decodePolicy(ref string, raw []byte) (*Policy, error) {
	return policy.DecodePolicy(ref, raw)
}
func PolicyStateFile(root string) string               { return policy.PolicyStateFile(root) }
func ReadPolicyState(root string) (PolicyState, error) { return policy.ReadPolicyState(root) }
func contentHash(raw []byte) string                    { return policy.ContentHash(raw) }
func readPolicyContent(ref string) (*Policy, []byte, string, error) {
	return policy.ReadPolicyContent(ref)
}
func readPolicyContentAt(root, ref string) (*Policy, []byte, string, error) {
	return policy.ReadPolicyContentAt(root, ref)
}
func EffectivePolicy(root, ref string) (*Policy, error) { return policy.EffectivePolicy(root, ref) }

var compiledInSMStates = []string{
	string(runrecovery.StateRunEnded),
	string(runrecovery.StateRetryBreakerHeld),
	string(runrecovery.StateMechanicTriaging),
	string(runrecovery.StateCloseObsolete),
	string(runrecovery.StateRetryWithBrief),
	string(runrecovery.StateAmendOrSplit),
	string(runrecovery.StateFileDefectAndWait),
	string(runrecovery.StateEscalateWhale),
	string(runrecovery.StateRunLinkMissingHeld),
	string(runrecovery.StateRunUnjudgedHeld),
	string(runrecovery.StateRepeatingCallHeld),
	string(runrecovery.StateInvestigating),
	string(runrecovery.StateFreshAttempt),
	string(runrecovery.StateGenerationCleared),
	string(holdlifecycle.StateUnheld),
	string(holdlifecycle.StateTransientFaultHeld),
	string(holdlifecycle.StateCandidateFaultHeld),
	string(holdlifecycle.StateTriageFaultHeld),
	string(holdlifecycle.StateStaleBaseFaultHeld),
	string(holdlifecycle.StateStaleBaseRestage),
	string(holdlifecycle.StateNonRetryableFaultHeld),
	string(holdlifecycle.StateRetryAuthorized),
	string(holdlifecycle.StateRetryRefused),
	string(holdlifecycle.StateCleared),
}

// CompileDomainPolicy verifies the repository's escalation pack against the live
// drain registries and parsed .sm topology.
func CompileDomainPolicy(root string) (*tillrpolicy.EffectivePolicy, error) {
	loop, seats := domainPolicyRegistryBindings()
	return domainpolicy.CompileVerified(root, loop, seats, tillrpolicy.WithKnownSMStates(compiledInSMStates...))
}
func ReadSeatProfile(ctx context.Context, storePath string) (SeatProfileSelection, bool, error) {
	return policy.ReadSeatProfile(ctx, storePath)
}
func ResolveSeatProfileSelection(configDir string, sel SeatProfileSelection) (string, []string, []string, error) {
	return policy.ResolveSeatProfileSelection(configDir, sel)
}

func (l *Loop) currentPolicy() *Policy {
	l.policyMu.RLock()
	defer l.policyMu.RUnlock()
	return l.cfg.Policy
}

func (l *Loop) allPolicies() ([]*Policy, int) {
	l.policyMu.RLock()
	defer l.policyMu.RUnlock()
	return policy.AllPolicies(l.cfg.Policy, l.profilePolicies, l.policyState.ProfileIndex)
}

func CheckQuotaGroups(policies ...*Policy) error {
	return policy.CheckQuotaGroups(policies...)
}

func (l *Loop) refreshPolicy() error {
	if err := checkloop.CompileRoot(l.cfg.Root); err != nil {
		return err
	}
	target := policy.ReloadTarget{PolicyRef: &l.cfg.PolicyRef, Source: &l.cfg.PolicySource, Profile: &l.cfg.PolicyProfile, Profiles: &l.cfg.PolicyProfiles, ProfileRefs: &l.cfg.PolicyProfileRefs, Loaded: &l.profilePolicies, ConfigDir: l.cfg.ConfigDir, ResolveLower: l.cfg.ResolveLowerPolicy}
	err := policy.RefreshPolicyWithStore(context.Background(), l.cfg.Root, l.cfg.Store, target, l.cfg.Now, &l.policyMu, &l.cfg.Policy, &l.policyState, &l.policyRecorded, l.reportf)
	l.actors.SignalClosedProbe()
	return err
}

// Forwarding wrappers for seat_escalation.go.
func readEscalations(r *store.Reader) (map[string][]seatEscalation, error) {
	return policy.ReadEscalations(r)
}
func readEscalationsForItems(r *store.Reader, itemIDs, runIDs []string) (map[string][]seatEscalation, error) {
	return policy.ReadEscalationsForItems(r, itemIDs, runIDs)
}
func escalatedBackend(escalations []seatEscalation, p *Policy) string {
	return policy.EscalatedBackend(escalations, p)
}
func (l *Loop) escalateSeat(ctx context.Context, itemID, runID, seat, from string) (string, error) {
	return policy.EscalateSeat(ctx, l.cfg.Store, l.cfg.Policy, l.cfg.Now, itemID, runID, seat, from)
}

// Forwarding wrappers for quota_window.go.
func refusedWindow(rec run.Record) (string, float64, time.Time, bool) {
	return policy.RefusedWindow(rec)
}
func (l *Loop) recordBackendWindow(ctx context.Context, rec run.Record) error {
	policies, _ := l.allPolicies()
	if err := policy.RecordBackendWindow(ctx, l.cfg.Store, l.cfg.Now, rec, policies, l.pauseQuotaPeers); err != nil {
		return err
	}
	return l.selectProfile(ctx)
}
func reopenBackendWindow(tx *store.Tx, backend string, probeSeq int64, at time.Time) error {
	return policy.ReopenBackendWindow(tx, backend, probeSeq, at)
}
func readShutBackends(r *store.Reader, at time.Time) (map[string]bool, error) {
	return policy.ReadShutBackends(r, at)
}
func readBackendWindows(r *store.Reader, at time.Time) (map[string]time.Time, error) {
	return policy.ReadBackendWindows(r, at)
}

// Forwarding wrappers for alarm_report.go.
func alarmPolicy(p *Policy, since time.Time) *alarms.Policy { return policy.AlarmPolicy(p, since) }
func (l *Loop) reportAlarms(ctx context.Context, at time.Time) {
	policies, active := l.allPolicies()
	profiles := policy.ProfileInputs{Policies: policies, Active: active}
	policy.ReportAlarms(ctx, l.cfg.Store, at, l.currentPolicy(), l.policyState.At, profiles, readInfrastructureClosed, &l.passReports.alarms, l.reportf)
}
func (l *Loop) reportAlarmChanges(active []alarms.Alarm) {
	policy.ReportAlarmChanges(active, &l.passReports.alarms, l.reportf)
}

// Forwarding wrappers for dispatch_decline.go.

// declineStateChanged is the claim-time decline reason for a plan whose input version no
// longer matches the store: the plan is stale, not refused.
const declineStateChanged = "item or lane state changed since planning"

func isDispatch(d Decision) bool { return policy.IsDispatchAction(d.Action) }
func (l *Loop) recordDispatchDecline(ctx context.Context, d Decision, at time.Time, reason, waitingOn string) error {
	l.dispatchDeclines.Add(1)
	if reason == declineStateChanged {
		l.stateChangedDeclines.Add(1)
	}
	return policy.RecordDispatchDecline(ctx, l.cfg.Store, d.ItemID, d.DecisionID, d.LaneID, runRequestID(d), at, reason, waitingOn, l.cfg.Now, l.writeTx, l.recordBusyWrite, l.reportf)
}

// runRequestID returns the decision's run ID, or "" when the decision carries no run request.
func runRequestID(d Decision) string {
	if d.RunRequest == nil {
		return ""
	}
	return d.RunRequest.RunID
}
func dispatchStartedAfter(r *store.Reader, runID string, seq int64) (bool, error) {
	return policy.DispatchStartedAfter(r, runID, seq)
}
func readDispatchDeclines(r *store.Reader) (map[string]dispatchDecline, error) {
	return policy.ReadDispatchDeclines(r)
}
func readDispatchDeclinesForItems(r *store.Reader, itemIDs []string) (map[string]dispatchDecline, error) {
	return policy.ReadDispatchDeclinesForItems(r, itemIDs)
}

// Forwarding wrappers for seat_shares.go.
func keepSeatWait(tx *store.Tx, claim func() error) error { return policy.KeepSeatWait(tx, claim) }
func seatClaim(p *Policy, claim func(context.Context, *store.Tx) error) func(context.Context, *store.Tx) error {
	return policy.SeatClaim(p, claim)
}
func waitingSeatBackend(r *store.Reader, runID, seat string, list []string) (string, error) {
	return policy.WaitingSeatBackend(r, runID, seat, list)
}

// Forwarding wrappers for quota_probe.go.
func decodeQuota(raw []byte, at time.Time) ([]QuotaWindow, error) { return policy.DecodeQuota(raw, at) }
func readQuotaStatuses(r *store.Reader) ([]QuotaStatus, error)    { return policy.ReadQuotaStatuses(r) }
func quotaFresh(q QuotaStatus, command string, at time.Time) bool {
	return policy.QuotaFresh(q, command, at)
}
func (l *Loop) refreshQuotas(ctx context.Context) error {
	policies, activeIdx := l.allPolicies()
	if err := policy.RefreshQuotas(ctx, l.cfg.Root, l.cfg.Store, &l.quotaMu, policies, activeIdx, l.cfg.Now, l.reportf); err != nil {
		return err
	}
	return l.selectProfile(ctx)
}

// quotaPoolDue reports whether an unscoped refresh would probe a quota pool now.
// A read error counts as due, so the ordinary sync step reports it.
func (l *Loop) quotaPoolDue(ctx context.Context) bool {
	policies, activeIdx := l.allPolicies()
	due, err := policy.QuotaPoolDue(ctx, l.cfg.Store, policies, activeIdx, l.cfg.Now)
	return err != nil || due
}

// refreshQuotasForced is refreshQuotas for loop startup, bypassing the fresh-reading cache.
func (l *Loop) refreshQuotasForced(ctx context.Context) error {
	policies, activeIdx := l.allPolicies()
	if err := policy.RefreshQuotasForced(ctx, l.cfg.Root, l.cfg.Store, &l.quotaMu, policies, activeIdx, l.cfg.Now, l.reportf); err != nil {
		return err
	}
	return l.selectProfile(ctx)
}
func readQuotaOnlyShut(r *store.Reader, at time.Time, p *Policy) (map[string]bool, error) {
	return policy.ReadQuotaOnlyShut(r, at, p)
}

// Forwarding wrappers for quota_continue.go.
func quotaPauseBackend(r *store.Reader, id string) (string, error) {
	return policy.QuotaPauseBackend(r, id)
}
func (l *Loop) quotaInterrupted(ctx context.Context, id string) (bool, error) {
	return policy.QuotaInterrupted(ctx, l.cfg.Store, id)
}
func (l *Loop) holdQuotaRun(ctx context.Context, d Decision, backend string) error {
	return policy.HoldQuotaRun(ctx, l.cfg.Store, d.RunRequest.RunID, d.ItemID, d.LaneID, backend, l.cfg.Now())
}
func (l *Loop) clearQuotaPause(ctx context.Context, id string) error {
	return policy.ClearQuotaPause(ctx, l.cfg.Store, id)
}

// Forwarding wrappers for failover.go.
func ClassifyAttempt(rec run.Record, log string) AttemptClass {
	class := policy.ClassifyAttempt(rec, log)
	if class == AttemptAnswered && hasPiTransportError(rec) {
		// A pre-fix run exited 0 on a provider-refused last turn; its stream says so.
		return AttemptInfrastructure
	}
	return class
}
func ReclassifyStoreFault(class AttemptClass, diagnostic string) AttemptClass {
	return policy.ReclassifyStoreFault(class, diagnostic)
}
func (l *Loop) saveInterruptedOutcome(ctx context.Context, rec run.Record) error {
	return policy.SaveInterruptedOutcome(ctx, l.cfg.Store, rec)
}
func RecordAdapterRefusal(rec run.Record, log string) (string, bool) {
	return policy.RecordAdapterRefusal(rec, log)
}
func AdapterRefusal(log string) (string, bool) { return policy.AdapterRefusal(log) }
func reportFooter(log string) string           { return policy.ReportFooterWord(log) }
func readableFooter(footer string) bool        { return policy.ReadableFooter(footer) }
func unreadFooterReason(footer string) string  { return policy.UnreadFooterReason(footer) }
func readRunJudgmentsAndEndings(r *store.Reader) (map[string]bool, map[string]int64, map[string][]byte, error) {
	return policy.ReadRunJudgmentsAndEndings(r)
}
func logTail(refs []run.ArtifactRef) string    { return policy.LogTail(refs) }
func rawLogTail(refs []run.ArtifactRef) string { return policy.RawLogTail(refs) }
func readFileTail(path string) string          { return policy.ReadFileTail(path) }

// Forwarding wrappers for backend_outcomes.go and backend_availability.go.
func backendAvailabilityChanged(r *store.Reader, after int64) (bool, error) {
	return policy.BackendAvailabilityChanged(r, after)
}
func queryBackendOutcomes(r *store.Reader, afterSeq int64) ([]backendOutcome, int, error) {
	return policy.QueryBackendOutcomes(r, afterSeq)
}
func queryOfferedSeqs(r *store.Reader, afterSeq int64) ([]int64, error) {
	return policy.QueryOfferedSeqs(r, afterSeq)
}
func isUnknownFaceFailure(rec run.Record, log string) bool {
	return policy.IsUnknownFaceFailure(rec, log)
}
func rollPendingAt(r *store.Reader, atSeq int64) (bool, error) {
	return policy.RollPendingAt(r, atSeq)
}
func readInterruptedRuns(r *store.Reader) (map[string]bool, map[string]bool, error) {
	return policy.ReadInterruptedRuns(r)
}
func queryBackendProbes(r *store.Reader, afterSeq int64) (map[string]int64, error) {
	return policy.QueryBackendProbes(r, afterSeq)
}
func resolveInfrastructureClosed(r *store.Reader, outcomes []backendOutcome, probes map[string]int64, prev map[string]backendOutcome) (map[string]backendOutcome, error) {
	return policy.ResolveInfrastructureClosed(r, outcomes, probes, prev)
}
func populateClosedBackendRecords(r *store.Reader, closed, prev map[string]backendOutcome) error {
	return policy.PopulateClosedBackendRecords(r, closed, prev)
}

// Forwarding wrappers for backend_move.go.
func recordBackendMoveTx(tx *store.Tx, move BackendMove, at time.Time) error {
	return policy.RecordBackendMoveTx(tx, move, at)
}
func recordBackendMove(ctx context.Context, storePath string, move BackendMove, at time.Time) error {
	return policy.RecordBackendMove(ctx, storePath, move, at)
}
func seatCurrentBackend(p *Policy, itemID, seat string) (string, bool) {
	return policy.SeatCurrentBackend(p, itemID, seat)
}
func seatAllowsBackend(p *Policy, itemID, seat, backend string) bool {
	return policy.SeatAllowsBackend(p, itemID, seat, backend)
}
func resolveInterruptedBackend(p *Policy, itemID, seat, prevBackend string, shut map[string]bool) (string, *BackendMove, bool) {
	return policy.ResolveInterruptedBackend(p, itemID, seat, prevBackend, shut)
}
func resolveStepBackend(p *Policy, itemID, seat, prevBackend string, shut map[string]bool) (string, *BackendMove, bool) {
	return policy.ResolveStepBackend(p, itemID, seat, prevBackend, shut)
}

// Forwarding wrapper for profile_select.go: switch the profile in force on a quota fact.
func (l *Loop) selectProfile(ctx context.Context) error {
	return l.profileSwitcher().Select(ctx)
}

func (l *Loop) profileSwitcher() policy.ProfileSwitcher {
	return policy.ProfileSwitcher{Root: l.cfg.Root, Store: l.cfg.Store, PolicyRef: l.cfg.PolicyRef, Now: l.cfg.Now, Mu: &l.policyMu, Active: &l.cfg.Policy, Profiles: l.profilePolicies, State: &l.policyState, Recorded: &l.policyRecorded, Reportf: l.reportf, ReadClosed: readInfrastructureClosed}
}

// selectStartupProfile puts the profile the stored quota facts choose in force as
// startup state, recording no drain.profile-switched event (profile_select.go).
func (l *Loop) selectStartupProfile(ctx context.Context) error {
	return l.profileSwitcher().Startup(ctx)
}
