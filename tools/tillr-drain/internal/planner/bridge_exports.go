package planner

import (
	"context"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/desk"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/holdcause"
	"github.com/mschulkind-oss/tillr-drain/internal/lanepool"
	policyPkg "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

type (
	PlanDetails = planDetails
	RunHistory  = runHistory
	Retry       = retry
	ItemEdge    = lanepool.ItemEdge
)

func PolicyHasBackend(pol *policyPkg.Policy, backend string) bool {
	return policyHasBackend(pol, backend)
}

func ActiveLeases(r *store.Reader, now time.Time, lanes []string) ([]LaneLease, error) {
	return activeLeases(r, now, lanes)
}

func ActiveLeasesExcept(r *store.Reader, now time.Time, lanes []string, exceptLane, exceptRunID string) ([]LaneLease, error) {
	return activeLeasesExcept(r, now, lanes, exceptLane, exceptRunID)
}

func BackendMissingReason(seat, backend string) string {
	return backendMissingReason(seat, backend)
}

func CompanionSlug(design string) string { return companionSlug(design) }
func DesignSlug(design string) string    { return designSlug(design) }
func EdgesNameAny(edges []ItemEdge, set map[string]bool) bool {
	return edgesNameAny(edges, set)
}
func IdentifyDecision(d *Decision) { identifyDecision(d) }
func IndexPriorRuns(priors map[string][]policyPkg.PriorRun) (map[string]policyPkg.AttemptClass, map[string]string) {
	return indexPriorRuns(priors)
}
func IsMechanicDecision(d Decision, row ItemRow) bool { return isMechanicDecision(d, row) }
func IsPreVerifyS1Refusal(e RefusalPayload) bool      { return isPreVerifyS1Refusal(e) }
func ItemFence(allowed []string) []string             { return itemFence(allowed) }
func MayMaskPendingWorker(d Decision) bool            { return mayMaskPendingWorker(d) }
func NamedWaitHold(def definition.Definition, hold obstacles.Hold, id string, wait item.WaitingOn, attempt int) Decision {
	return namedWaitHold(def, hold, id, wait, attempt)
}
func OverrideIDs(pol *policyPkg.Policy) []string { return overrideIDs(pol) }
func PlanDefinitionWith(ctx context.Context, readTx func(func(*store.Reader) error) error, singleReader *store.Reader, tick Pass, pol *policyPkg.Policy, questions docintake.QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	return planDefinitionWith(ctx, readTx, singleReader, tick, pol, questions, def)
}
func PlanWithDetails(ctx context.Context, r *store.Reader, tick Pass, pol *policyPkg.Policy, questions docintake.QuestionSource, def definition.Definition, details *PlanDetails) ([]record.Envelope, error) {
	return planWithDetails(ctx, r, tick, pol, questions, def, details)
}
func PlannerDocumentKey(root, doc string) string { return plannerDocumentKey(root, doc) }
func PromoteBlockersWithWorks(r *store.Reader, items []ItemRow, edges map[string][]ItemEdge, works map[string]*PendingWork, def definition.Definition) ([]ItemRow, error) {
	return promoteBlockersWithWorks(r, items, edges, works, def)
}
func ReadAttemptInputs(r *store.Reader, hasNodes bool, id string, priors []policyPkg.PriorRun, byRun map[string]*PendingWork) (int, int, error) {
	return readAttemptInputs(r, hasNodes, id, priors, byRun)
}
func ReadEdgesForItems(r *store.Reader, itemIDs []string) (map[string][]ItemEdge, error) {
	return readEdgesForItems(r, itemIDs)
}
func ReadItemEdges(r *store.Reader, itemID string) ([]ItemEdge, error) {
	return readItemEdges(r, itemID)
}
func ReadItems(r *store.Reader) ([]ItemRow, error) { return readItems(r) }
func ReadItemByID(r *store.Reader, id string) (ItemRow, bool, error) {
	if id == "" {
		return ItemRow{}, false, nil
	}
	def, err := definition.ForReader(r)
	if err != nil {
		return ItemRow{}, false, err
	}
	rows, err := readItemsByIDs(r, def.Parsed, id)
	if err != nil || len(rows) == 0 {
		return ItemRow{}, false, err
	}
	return rows[0], true, nil
}
func ReadLanes(r *store.Reader, now time.Time) (map[string]bool, error) {
	return readLanes(r, now)
}
func ReadMissingItemStates(r *store.Reader, states map[string]string, candidateIDs []string) error {
	return readMissingItemStates(r, states, candidateIDs)
}
func ReadMissingItemStatesAndFindings(r *store.Reader, states map[string]string, findings map[string]bool, candidateIDs []string) error {
	return readMissingItemStatesAndFindings(r, states, findings, candidateIDs)
}
func ReadOpenItems(r *store.Reader, def definition.Definition, extraIDs ...string) ([]ItemRow, error) {
	return readOpenItems(r, def, extraIDs...)
}
func ReadItemsByIDs(r *store.Reader, def definition.Definition, ids ...string) ([]ItemRow, error) {
	return readItemsByIDs(r, def, ids...)
}
func ReadOpenRunIDs(r *store.Reader, itemIDs []string) ([]string, error) {
	return readOpenRunIDs(r, itemIDs)
}
func ReadReplacesMap(r *store.Reader) (map[string]string, error) { return readReplacesMap(r) }
func ReadRunHistory(r *store.Reader) (RunHistory, error)         { return readRunHistory(r) }
func ReadRunHistoryForItems(r *store.Reader, itemIDs, runIDs []string) (RunHistory, error) {
	return readRunHistoryForItems(r, itemIDs, runIDs)
}
func ReadRunIDs(r *store.Reader, itemID string) ([]string, error) { return readRunIDs(r, itemID) }
func ResolveReplacedEdges(def definition.Definition, states map[string]string, findings map[string]bool, replaces map[string]string, edges map[string][]ItemEdge) map[string][]ItemEdge {
	return resolveReplacedEdges(def, states, findings, replaces, edges)
}
func ResolveReplacedTarget(def definition.Definition, states map[string]string, findings map[string]bool, replaces map[string]string, target string) string {
	return resolveReplacedTarget(def, states, findings, replaces, target)
}
func Stamp(at time.Time) string { return stamp(at) }

var (
	PlanDefinitionCalls = &planDefinitionCalls
	PlanItemsHook       = &planItemsHook
)

func CheckHoldRepeatDigest(r *store.Reader, itemID, headSHA string) (string, error) {
	return checkHoldRepeatDigest(r, itemID, headSHA)
}
func ComputeAttemptInputs(id string, count int, priors []policyPkg.PriorRun, ids []string, byRun map[string]*PendingWork) (int, int) {
	return computeAttemptInputs(id, count, priors, ids, byRun)
}
func PickDesigner(latest *desk.LastDesigner, saved []*desk.LastDesigner, req *run.Request) *desk.LastDesigner {
	return pickDesigner(latest, saved, req)
}
func PlanDefinition(r *store.Reader, tick Pass, pol *policyPkg.Policy, questions docintake.QuestionSource, def definition.Definition) ([]record.Envelope, error) {
	return planDefinition(r, tick, pol, questions, def)
}
func PromoteBlockers(r *store.Reader, items []ItemRow, edges map[string][]ItemEdge, def definition.Definition) ([]ItemRow, error) {
	return promoteBlockers(r, items, edges, def)
}
func ReadAllRunIDs(r *store.Reader) (map[string][]string, error) {
	return readAllRunIDs(r)
}
func ReadEdges(r *store.Reader) (map[string][]ItemEdge, error) { return readEdges(r) }
func ReadLandedAttemptsForItems(r *store.Reader, itemIDs []string) (map[string]int, error) {
	return readLandedAttemptsForItems(r, itemIDs)
}
func ReadSplitCallDesignAttempts(r *store.Reader, itemIDs []string) (map[string]map[int]bool, error) {
	return readSplitCallDesignAttempts(r, itemIDs)
}

func (p *Planner) FreeLaneForItem(itemID string, express bool) (string, bool) {
	return p.freeLaneForItem(itemID, express)
}
func (p *Planner) NotDue(item ItemRow) bool { return p.notDue(item) }
func (p *Planner) AssignLane(lane string)   { p.assignLane(lane) }
func (p *Planner) ClaimOrdinaryAgentSlot(express, isCommand bool, lane, runKey string) {
	p.claimOrdinaryAgentSlot(express, isCommand, lane, runKey)
}
func (p *Planner) ClaimAgentSlotFor(express, isMechanic, isCommand bool, lane, runKey, backend, seat string, work WorkClaim) {
	p.claimAgentSlotFor(express, isMechanic, isCommand, lane, runKey, backend, seat, work)
}
func (p *Planner) ExclusiveStartHold(itemID string, exclusive bool) (string, string) {
	return p.exclusiveStartHold(itemID, exclusive)
}
func (p *Planner) InputDecision(runID string) Decision { return p.inputDecision(runID) }
func (p *Planner) Lands() bool                         { return p.lands() }
func (p *Planner) LastCapHold() string                 { return p.lastCapHold }
func (p *Planner) LastCapDeferred() string             { return p.lastCapDeferred }
func (p *Planner) CapHoldReason() string               { return p.capHoldReason() }
func (p *Planner) NextAttempt(id string) int           { return p.nextAttempt(id) }
func (p *Planner) OrdinaryAgentSlotOpen(express, isCommand bool, runKey string) bool {
	return p.ordinaryAgentSlotOpen(express, isCommand, runKey)
}
func (p *Planner) AgentSlotOpenFor(express, isMechanic, isCommand bool, runKey, backend, seat string, work WorkClaim) bool {
	return p.agentSlotOpenFor(express, isMechanic, isCommand, runKey, backend, seat, work)
}
func (p *Planner) CapCheckOpen(backend, seat, runKey string, work WorkClaim) bool {
	return p.capCheckOpen(backend, seat, runKey, work)
}
func (p *Planner) ClaimCapSlot(backend, seat, lane, pool, runKey string, work WorkClaim) {
	p.claimCapSlot(backend, seat, lane, pool, runKey, work)
}
func (p *Planner) RecordPlannedStart(itemID string, exclusive bool, runKey string) {
	p.recordPlannedStart(itemID, exclusive, runKey)
}
func (p *Planner) Request(itemID, laneID, backendName string) *run.Request {
	return p.request(itemID, laneID, backendName)
}
func (p *Planner) RetainedLaneFreeFor(id, itemID string) bool {
	return p.retainedLaneFreeFor(id, itemID)
}
func (p *Planner) WithReader(fn func(*store.Reader) error) error {
	return p.withReader(fn)
}
func (p *Planner) ConflictDecision(row ItemRow, c item.Conflict) Decision {
	return p.conflictDecision(row, c)
}
func (p *Planner) Decide(row ItemRow, edges []ItemEdge) Decision { return p.decide(row, edges) }
func (p *Planner) DeclaredClaims(it ItemRow, d Decision) []string {
	return p.declaredClaims(it, d)
}
func (p *Planner) FreeLane(express ...bool) (string, bool) { return p.freeLane(express...) }
func (p *Planner) HoldCause(itemID, reason string) *holdcause.Statement {
	return p.holdCause(itemID, reason)
}
func (p *Planner) OverBudgetThrottle(row ItemRow) string { return p.overBudgetThrottle(row) }
func (p *Planner) PostLandingAttemptFor(id string, attempt int) int {
	return p.postLandingAttemptFor(id, attempt)
}
func (p *Planner) QuestionState(it ItemRow) questionState { return p.questionState(it) }
func (p *Planner) RetryCandidate(itemID, runID string) *RetryCandidate {
	return p.retryCandidate(itemID, runID)
}
func (p *Planner) RetryFor(itemID string) *Retry        { return p.retryFor(itemID) }
func (p *Planner) RetryHoldReason(itemID string) string { return p.retryHoldReason(itemID) }
func (p *Planner) ReturnedEnding(itemID string) *ReturnedEnding {
	return p.returnedEnding(itemID)
}
func (p *Planner) SeedLivePaths(items []ItemRow, works map[string]*PendingWork, faults map[string]runhistory.ItemFault, root string) {
	p.seedLivePaths(items, works, faults, root)
}
func (p *Planner) SplitPartSkipClassify(it ItemRow, known map[string]bool) bool {
	return p.splitPartSkipClassify(it, known)
}
func (p *Planner) StaticClaims(it ItemRow, d Decision) []string { return p.staticClaims(it, d) }
func (p *Planner) Unanchored(it ItemRow) bool                   { return p.unanchored(it) }
func (p *Planner) WorktreeBoundReached(itemID string) (bool, string) {
	return p.worktreeBoundReached(itemID)
}
