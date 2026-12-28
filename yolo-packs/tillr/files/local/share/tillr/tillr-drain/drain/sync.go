// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr-drain/internal/bgactors"
	"github.com/mschulkind-oss/tillr-drain/internal/conflictcache"
	"github.com/mschulkind-oss/tillr-drain/internal/gateland"
	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// SyncOutcome is what the loop's startup sync did, read from the item.sync record the item
// binary prints. Notes are pre-rendered as `file:line (heading) item: rule: message`, the
// form the item face prints them in, because the loop only reports them.
// SyncSkippedBlock is one unfenced item directive outside the selected roadmap scope.
type SyncSkippedBlock struct {
	File   string `json:"file"`
	ItemID string `json:"item_id"`
}

type SyncOutcome struct {
	// ItemFaults retains attribution instead of making readers parse display text.
	SkippedBlocks  []SyncSkippedBlock `json:"skipped_blocks,omitempty"`
	SkippedCount   int                `json:"skipped_count,omitempty"`
	SkippedFiles   []string           `json:"skipped_files,omitempty"`
	ItemFaults     map[string]string  `json:"item_faults,omitempty"`
	Created        int                `json:"created"`
	Updated        int                `json:"updated"`
	Unchanged      int                `json:"unchanged"`
	Frozen         []string           `json:"frozen,omitempty"`
	Findings       []string           `json:"findings,omitempty"`
	Warnings       int                `json:"warnings"`
	UnsharedOpen   int                `json:"unshared_open"`
	StaleDocBlocks int                `json:"stale_doc_blocks"`
	// Skipped names why no sync ran, for a step set that drives no repository.
	Skipped string `json:"skipped,omitempty"`
	// CharterSyncError holds the charter-sync-failed detail when trunk charter.json failed sync.
	CharterSyncError string `json:"charter_sync_error,omitempty"`
}

// Line is the outcome as the loop's one summary line.
func (o SyncOutcome) Line() string {
	if o.Skipped != "" {
		return "sync skipped: " + o.Skipped
	}
	skippedCount := o.SkippedCount
	if skippedCount == 0 && len(o.SkippedBlocks) > 0 {
		skippedCount = len(o.SkippedBlocks)
	}
	skipped := ""
	if skippedCount > 0 {
		skipped = fmt.Sprintf(", skipped %d", skippedCount)
	}
	return fmt.Sprintf("sync: created %d, updated %d, unchanged %d, frozen %d, findings %d, warnings %d%s; unshared_open: %d; stale_doc_blocks: %d",
		o.Created, o.Updated, o.Unchanged, len(o.Frozen), len(o.Findings), o.Warnings, skipped, o.UnsharedOpen, o.StaleDocBlocks)
}

// syncNote is one finding, warning or frozen definition in the item.sync payload.
type syncNote struct {
	File    string `json:"file"`
	Heading string `json:"heading"`
	Line    int    `json:"line"`
	ItemID  string `json:"item_id"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

func (n syncNote) String() string {
	where := fmt.Sprintf("%s:%d", n.File, n.Line)
	if n.Heading != "" {
		where += " (" + n.Heading + ")"
	}
	if n.ItemID != "" {
		where += " " + n.ItemID
	}
	return fmt.Sprintf("%s: %s: %s", where, n.Rule, n.Message)
}

// syncPayload is the part of the item.sync payload the loop reads.
type syncPayload struct {
	SkippedBlocks  []SyncSkippedBlock `json:"skipped_blocks"`
	SkippedCount   int                `json:"skipped_count"`
	SkippedFiles   []string           `json:"skipped_files"`
	CreatedCount   int                `json:"created_count"`
	UpdatedCount   int                `json:"updated_count"`
	UnchangedCount int                `json:"unchanged_count"`
	Frozen         []syncNote         `json:"frozen"`
	Findings       []syncNote         `json:"findings"`
	Warnings       []syncNote         `json:"warnings"`
	UnsharedOpen   int                `json:"unshared_open"`
	StaleDocBlocks int                `json:"stale_doc_blocks"`
}

// SetSyncRoadmaps replaces the roadmap list used on subsequent Sync calls.
func (s *ProcessSteps) SetSyncRoadmaps(roadmaps []string) {
	s.syncRoadmapsMu.Lock()
	defer s.syncRoadmapsMu.Unlock()
	if len(roadmaps) == 0 {
		s.SyncRoadmaps = nil
		return
	}
	s.SyncRoadmaps = append([]string(nil), roadmaps...)
}

func (s *ProcessSteps) syncRoadmaps() []string {
	s.syncRoadmapsMu.RLock()
	defer s.syncRoadmapsMu.RUnlock()
	return append([]string(nil), s.SyncRoadmaps...)
}

// SyncRefusedError is a sync the item binary ran and refused, as opposed to one
// that could not start or open the store. The refusal is about the documents against the
// queue, so the loop records it and keeps running on the queue the store already holds.
type SyncRefusedError struct{ Err error }

func (e *SyncRefusedError) Error() string { return e.Err.Error() }
func (e *SyncRefusedError) Unwrap() error { return e.Err }

// Sync runs `tillr-item sync` over the loop's repository and store. Exit 1 with a record
// says a document carried a finding, and the documents without one were written. Exit 1
// without a record or exit usage is a refusal; the loop keeps running on the stored queue.
// Other exits, or a binary that cannot be started, are faults.
func (s *ProcessSteps) Sync(ctx context.Context) (SyncOutcome, error) {
	if s.ItemBin == "" {
		return SyncOutcome{}, Usagef("the loop was given no item binary: it cannot read the queue from the documents")
	}
	if s.Root == "" {
		return SyncOutcome{Skipped: "the step set names no repository root"}, nil
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	args := []string{"sync", "--store", s.Store, "--root", s.Root,
		"--now", now().UTC().Format(time.RFC3339), "--json"}
	for _, roadmap := range s.syncRoadmaps() {
		args = append(args, "--roadmap", roadmap)
	}
	if len(s.QuestionsCmd) > 0 {
		args = append(args, "--questions-cmd", strings.Join(s.QuestionsCmd, " "))
	}
	cmd := exec.CommandContext(ctx, s.ItemBin, args...)
	var stderr stderrTail
	cmd.Stderr = &stderr
	subprocenv.FromBase(append(s.baseEnv(), s.ChildEnv...)).Apply(cmd)
	if s.childEnvValue("TILLR_SQLITE_TRACE") == "1" {
		traces := &sqliteTraceForwarder{Output: s.traceWriter()}
		cmd.Stderr = io.MultiWriter(&stderr, traces)
		defer traces.Flush()
	}
	// The sync files a landed design's companion-plan tasks in one write transaction, so it
	// takes the store's turn from the verdict and landed-state children (storeTurns).
	release, err := s.storeTurn(ctx)
	if err != nil {
		return SyncOutcome{}, err
	}
	out, err := cmd.Output()
	release()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit) && exit.ExitCode() == record.ExitNegative:
		if len(strings.TrimSpace(string(out))) == 0 {
			return SyncOutcome{}, &SyncRefusedError{Err: Usagef("%s sync could not run: %s", s.ItemBin, strings.TrimSpace(stderr.String()))}
		}
	case errors.As(err, &exit) && exit.ExitCode() == record.ExitIncompatible:
		// The store the loop was handed cannot be opened: the same fault the first tick would
		// answer, so it keeps the class the loop's face promises for it.
		return SyncOutcome{}, Incompatiblef("%s sync could not open the store %s: %s", s.ItemBin, s.Store, strings.TrimSpace(stderr.String()))
	case errors.As(err, &exit) && exit.ExitCode() == record.ExitUsage:
		return SyncOutcome{}, &SyncRefusedError{Err: Usagef("%s sync could not run: %s", s.ItemBin, strings.TrimSpace(stderr.String()))}
	default:
		return SyncOutcome{}, Externalf("%s sync could not run: %v: %s", s.ItemBin, err, strings.TrimSpace(stderr.String()))
	}
	var env struct {
		Kind    string      `json:"kind"`
		Payload syncPayload `json:"payload"`
	}
	if err := json.Unmarshal(out, &env); err != nil || env.Kind != item.SyncRecordKind {
		return SyncOutcome{}, Externalf("%s sync answered no item.sync record (%v): %s", s.ItemBin, err, strings.TrimSpace(string(out)))
	}
	p := env.Payload
	outcome := SyncOutcome{
		Created: p.CreatedCount, Updated: p.UpdatedCount, Unchanged: p.UnchangedCount,
		SkippedBlocks: p.SkippedBlocks, SkippedCount: p.SkippedCount,
		SkippedFiles: p.SkippedFiles,
		Warnings:     len(p.Warnings), UnsharedOpen: p.UnsharedOpen, StaleDocBlocks: p.StaleDocBlocks,
	}
	for _, n := range p.Frozen {
		outcome.Frozen = append(outcome.Frozen, n.String())
	}
	for _, n := range p.Findings {
		outcome.Findings = append(outcome.Findings, n.String())
		if n.Rule == item.RuleCharterSyncFailed {
			if outcome.CharterSyncError != "" {
				outcome.CharterSyncError += "; "
			}
			outcome.CharterSyncError += n.Message
		}
	}
	for _, n := range append(p.Frozen, p.Findings...) {
		// A finished item's stored definition stands by design, so its state-terminal note
		// holds nothing: it is reported, not recorded as a sync fault.
		if n.ItemID != "" && n.Rule != "state-terminal" {
			if outcome.ItemFaults == nil {
				outcome.ItemFaults = map[string]string{}
			}
			if outcome.ItemFaults[n.ItemID] != "" {
				outcome.ItemFaults[n.ItemID] += "; "
			}
			outcome.ItemFaults[n.ItemID] += n.String()
		}
	}
	if len(p.SkippedFiles) > 0 {
		if err := s.attributeSkippedDefinitions(ctx, p, &outcome); err != nil {
			return SyncOutcome{}, err
		}
	}
	return outcome, nil
}

// Item sync writes whole files atomically. A finding against A therefore leaves
// B stale too when both definitions live in the same skipped document.
func (s *ProcessSteps) attributeSkippedDefinitions(ctx context.Context, p syncPayload, outcome *SyncOutcome) error {
	canonical := func(file string) string {
		if !filepath.IsAbs(file) {
			file = filepath.Join(s.Root, file)
		}
		return filepath.Clean(file)
	}
	skipped := map[string]string{}
	for _, file := range p.SkippedFiles {
		detail := "definition sync skipped " + file
		for _, n := range p.Findings {
			if canonical(n.File) == canonical(file) {
				detail += "; " + n.String()
			}
		}
		skipped[canonical(file)] = detail
	}
	st, err := store.OpenRead(ctx, s.Store)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT item_id, body_ref FROM items`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, ref string
			if err := rows.Scan(&id, &ref); err != nil {
				return err
			}
			file, _, _ := strings.Cut(ref, "#")
			if detail, held := skipped[canonical(file)]; held {
				if outcome.ItemFaults == nil {
					outcome.ItemFaults = map[string]string{}
				}
				outcome.ItemFaults[id] = detail
			}
		}
		return rows.Err()
	})
}

// startSyncActor runs the document and comment sync background actor outside
// the scheduling pass (D-SN3, Section 5.7), woken by docs.changed (relay and
// inotify on tracked Markdown files) + resync and reconciled every
// StorePollInterval (15s default).
func (l *Loop) startSyncActor(ctx context.Context, result *LoopResult) func() {
	actorCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})

	l.actors.Ensure()
	l.mu.Lock()
	l.actors.Sync.Active = true
	timer := l.actors.Sync.Timer
	l.mu.Unlock()

	var watcher bgactors.DocsWatcher
	var watcherDone chan struct{}
	if !l.nonLanding && l.notifyEnabled() && l.cfg.Root != "" {
		if w := bgactors.NewDocsWatcher(l.cfg.Root); w != nil {
			watcher = w
			watcherDone = make(chan struct{})
			go func() {
				defer close(watcherDone)
				debounce := time.NewTimer(time.Hour)
				if !debounce.Stop() {
					select {
					case <-debounce.C:
					default:
					}
				}
				defer debounce.Stop()
				pending := false
				for {
					select {
					case <-actorCtx.Done():
						return
					case _, ok := <-w.Events():
						if !ok {
							return
						}
						if !pending {
							pending = true
							debounce.Reset(50 * time.Millisecond)
						}
					case <-debounce.C:
						if pending {
							pending = false
							l.actors.SignalDocsSync()
						}
					}
				}
			}()
		}
	}

	go func() {
		defer close(done)
		defer func() {
			l.mu.Lock()
			l.actors.Sync.Active = false
			l.mu.Unlock()
		}()
		wait := l.cfg.StorePollInterval
		if wait <= 0 {
			wait = DefaultFallbackPollInterval
		}
		gateland.RunLoopWithSource(actorCtx, wait, l.coordinatorFallbackTimer(timer), func() <-chan struct{} {
			return l.actors.SyncWakeChan()
		}, func(fromFallback bool) {
			if actorCtx.Err() != nil {
				return
			}
			beforeSeq, beforeErr := l.readEventHeadSeq(actorCtx)
			actionSeq, actionErr := l.actorEventHead(actorCtx, docsSyncRelevantEvent)
			if l.isRestartReplaced() {
				return
			}
			// An idle fallback returns early only when nothing changed and no quota
			// pool is due for a probe (D-RQR3). Explicit document wakes must still
			// run because a filesystem change need not have reached the store yet.
			if fromFallback && l.syncIdleFallbackUnchanged(actorCtx) && !l.quotaPoolDue(actorCtx) {
				return
			}
			// A docs-originated wake (DocsDirty) always runs. Any other explicit
			// wake that changed no store, trunk, or question-index input is a
			// duplicate and returns here.
			if !fromFallback && !l.actors.DocsDirty.Load() && !l.quotaPoolDue(actorCtx) && l.syncWakeUnchanged(actorCtx) {
				return
			}
			if stopped, err := l.stopRequested(actorCtx); stopped || err != nil {
				return
			}
			if due := l.quotaPoolDue(actorCtx); due && !l.actors.DocsDirty.Load() && l.actors.SyncInputsSnapshot().Known && l.syncWakeUnchanged(actorCtx) {
				if fromFallback && !l.syncIdleFallbackUnchanged(actorCtx) {
					// A missed notification or question-index recovery is not a quota-only wake.
				} else {
					beforeQuotaSeq := beforeSeq
					if err := l.refreshQuotas(actorCtx); err != nil {
						l.reportActorError(actorCtx, "sync", err)
						return
					}
					if beforeQuotaSeq >= 0 && l.quotaUpdatedAfter(actorCtx, beforeQuotaSeq) {
						l.signalPassWake()
					}
					return
				}
			}
			l.actors.DocsDirty.Store(false)
			if err := l.runSyncStep(actorCtx, result, false); err != nil {
				l.reportActorError(actorCtx, "sync", err)
				return
			}
			if actionErr == nil {
				l.actors.SetSyncInputs(bgactors.SyncInputs{Known: true, ActionSeq: actionSeq, Trunk: l.syncedTrunkSHA()})
			}
			if watcher != nil {
				l.updateDocsWatcherDirs(actorCtx, watcher)
			}
			if beforeErr == nil {
				if changed, err := l.hasEventAfterMatching(actorCtx, beforeSeq, func(kind, objectType string) bool {
					return !isIdleTelemetryEvent(kind, objectType) && !isBackendQuotaUpdate(kind, objectType)
				}); err == nil && changed {
					l.actors.DocsGen.Add(1)
					l.signalPassWake()
				}
			}
		})
	}()

	return func() {
		cancel()
		if watcher != nil {
			watcher.Close()
			<-watcherDone
		}
		<-done
	}
}

// Backend quota readings affect dispatch admission, not document sync.
func isBackendQuotaUpdate(kind, objectType string) bool {
	return kind == quotaUpdatedKind && objectType == "backend"
}

func docsSyncRelevantEvent(kind, objectType, phase string) bool {
	if kind == "drain.heavy-progress" {
		return phase == "ended"
	}
	return !isActionableFrontierAdvisory(kind, objectType) && !isBackendQuotaUpdate(kind, objectType)
}

// syncWakeUnchanged reports whether a non-docs sync wake repeats the last sync
// against the same docs-relevant store head and trunk tip. It answers false until a
// sync has recorded its inputs, so the first wake always runs.
func (l *Loop) syncWakeUnchanged(ctx context.Context) bool {
	recorded := l.actors.SyncInputsSnapshot()
	if !recorded.Known {
		return false
	}
	head, err := l.actorEventHead(ctx, docsSyncRelevantEvent)
	if err != nil || head != recorded.ActionSeq {
		return false
	}
	// An out-of-band trunk commit has no store event, so compare the live ref.
	trunk, _, ok := l.readLiveIdleRefs(ctx)
	if !ok {
		return false
	}
	return recorded.Trunk != "" && recorded.Trunk == trunk
}

func (l *Loop) syncIdleFallbackUnchanged(ctx context.Context) bool {
	if !l.idleFallbackUnchanged(ctx, true) {
		return false
	}
	if len(l.cfg.QuestionsCmd) > 0 && l.lastGoodQuestions() == nil {
		// The first successful question index can change a questions-unknown
		// hold without changing a document, store row, or ref. Keep retrying
		// the sync actor until that external input becomes available.
		return false
	}
	if l.nonLanding {
		return true
	}
	l.idleWait.snapMu.RLock()
	snap := l.idleWait.snap
	var snapTrunk string
	if snap != nil {
		snapTrunk = snap.trunkSHA
	}
	l.idleWait.snapMu.RUnlock()
	return snapTrunk != "" && snapTrunk == l.syncedTrunkSHA()
}

func (l *Loop) runSyncStep(ctx context.Context, result *LoopResult, startup bool) error {
	if !startup {
		l.actors.LandSettleMu.Lock()
		defer l.actors.LandSettleMu.Unlock()
	}
	l.actors.SyncMu.Lock()
	defer l.actors.SyncMu.Unlock()
	l.actors.Sync.Runs.Add(1)

	if err := l.refreshPolicy(); err != nil {
		return err
	}
	if !startup {
		if err := l.refreshQuotas(ctx); err != nil {
			return err
		}
	}
	if err := l.flushCommentDeliveries(ctx); err != nil {
		return err
	}
	syncedSHA := ""
	if !startup {
		var end func()
		if !l.actorsActive() {
			end = l.startPassPhase("refresh_documents")
		}
		var err error
		syncedSHA, err = l.refreshDocuments(ctx, result)
		if end != nil {
			end()
		}
		if err != nil {
			return err
		}
	}
	if startup || l.actorsActive() || syncedSHA != "" {
		if changed, err := l.refreshSyncPlannerCaches(ctx); err != nil {
			return err
		} else if changed {
			l.actors.DocsGen.Add(1)
			l.signalPassWake()
		}
	}
	if !l.nonLanding {
		if err := l.retireDesigners(ctx); err != nil {
			return err
		}
		if err := l.releaseGeneratedTriage(ctx); err != nil {
			return err
		}
		if err := l.settleUnansweredDesignRuns(ctx); err != nil {
			return err
		}
		if err := l.settleMisreadDesignAnswers(ctx); err != nil {
			return err
		}
	}
	if actionSeq, err := l.actorEventHead(ctx, docsSyncRelevantEvent); err == nil {
		l.actors.SetSyncInputs(bgactors.SyncInputs{Known: true, ActionSeq: actionSeq, Trunk: l.syncedTrunkSHA()})
	}
	return nil
}

// refreshSyncPlannerCaches preloads Vantage questions and document-sharing
// prerequisites outside the scheduling pass so pure passes invoke zero git or
// Vantage subprocesses. Store state is snapshotted in a short ReadTx and
// released before reading docs/ from disk or parsing item blocks.
func (l *Loop) refreshSyncPlannerCaches(ctx context.Context) (bool, error) {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.Store == "" {
		return false, nil
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false, err
	}
	defer s.Close()

	var declaredDef definition.Definition
	var needsQuestions bool
	var needSyncInputs bool
	var syncState item.SyncStoreState
	var intakes map[string]ideaIntakeResult
	var itemStates map[string]string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		declared, readErr := definition.ForReader(r)
		if readErr != nil {
			return readErr
		}
		declaredDef = declared.Parsed
		checkDoc := hasPrerequisite(declaredDef, definition.PrerequisiteDesignDocument)
		checkQuestions := hasPrerequisite(declaredDef, definition.PrerequisiteDesignQuestions)
		if !checkDoc && !checkQuestions {
			return nil
		}
		rows, readErr := readItems(r)
		if readErr != nil {
			return readErr
		}
		itemStates = make(map[string]string, len(rows))
		for _, row := range rows {
			itemStates[row.ItemID] = row.State
			// An item that records question waits needs the index even with no design
			// document, so its waits are read at the trunk the pass plans with.
			waitsOnQuestions := row.QuestionWaits != nil && len(row.QuestionWaits.Refs) > 0
			if !needsQuestions && !finishedState(declaredDef, row.State) && !itemIsComment(row.ItemID) && (row.DesignDoc != "" || waitsOnQuestions) {
				needsQuestions = true
			}
		}
		if checkDoc && declaredDef.Completes == "landing" {
			needSyncInputs = true
			syncState, readErr = item.ReadSyncStoreState(r)
			if readErr != nil {
				return readErr
			}
			intakes, readErr = readAllIdeaIntakes(r)
			if readErr != nil {
				return readErr
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}

	var docs []item.SyncDocument
	var docsErr error
	if needSyncInputs {
		docs, docsErr = docshare.ReadQueue(l.cfg.Root)
		if !needsQuestions && docsErr == nil {
			proseRewrite := l.proseRewriteSettings()
			if needed, needErr := item.NeedsDesignIndexFromState(syncState, item.SyncInput{Root: l.cfg.Root, Documents: docs, ProseRewrite: &proseRewrite}); needErr == nil && needed {
				needsQuestions = true
			}
		}
	}

	tip := l.syncedTrunkSHA()
	if tip == "" {
		tip = l.cachedTrunkTip()
	}
	if tip != "" {
		if saved, ok := LoadSavedQuestionsIndex(l.cfg.Root, tip, l.cfg.QuestionsCmd, true); ok {
			l.actors.SetLastGoodIndex(bgactors.IndexSnapshot{Questions: saved, TrunkSHA: tip, ReadAt: l.cfg.Now()})
		} else if needsQuestions {
			if l.lastGoodQuestions() == nil || !l.actorsActive() {
				l.refreshIndexSync(ctx, tip)
			} else {
				l.startIndexRefresh(ctx, tip)
			}
		}
	}

	if l.settingsUnreadable() {
		return false, nil
	}
	next := bgactors.DocPrereqsCache{Valid: true}
	if needSyncInputs {
		if docsErr != nil {
			return false, docsErr
		}
		unshared, rewriteHolds, rewriteOwnerHolds, err := documentPrerequisitesFromInputsWithDocs(l.cfg.Root, docs, syncState, intakes, itemStates)
		if err != nil {
			return false, err
		}
		next.Unshared = unshared
		next.RewriteHolds = rewriteHolds
		next.RewriteOwnerHolds = rewriteOwnerHolds
	}
	return l.actors.SetCachedDocPrereqs(next), nil
}

func (l *Loop) updateDocsWatcherDirs(ctx context.Context, w bgactors.DocsWatcher) {
	if l.cfg.Store == "" || l.cfg.Root == "" {
		return
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return
	}
	defer s.Close()

	var dataVersion int64
	var itemEventSeq int64
	dirs := map[string]bool{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var dvErr error
		dataVersion, dvErr = r.DataVersion()
		if dvErr != nil {
			return dvErr
		}
		if err := r.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM events WHERE object_type='item'`).Scan(&itemEventSeq); err != nil {
			return err
		}

		recorded := l.actors.DocsWatcherInputsSnapshot()
		if recorded.Known && recorded.DataVersion == dataVersion && recorded.ItemEventSeq == itemEventSeq {
			return nil
		}

		rows, err := r.Query(`SELECT DISTINCT COALESCE(body_ref,'') FROM items WHERE body_ref IS NOT NULL AND body_ref != ''`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var bodyRef string
			if err := rows.Scan(&bodyRef); err != nil {
				return err
			}
			if i := strings.IndexByte(bodyRef, '#'); i >= 0 {
				bodyRef = bodyRef[:i]
			}
			if bodyRef == "" {
				continue
			}
			path := bodyRef
			if !filepath.IsAbs(path) {
				path = filepath.Join(l.cfg.Root, path)
			}
			dirs[filepath.Dir(path)] = true
		}
		return rows.Err()
	})
	if err != nil {
		return
	}

	// Only advance the mark after both the projection and watcher update succeed.
	recorded := l.actors.DocsWatcherInputsSnapshot()
	if recorded.Known && recorded.DataVersion == dataVersion && recorded.ItemEventSeq == itemEventSeq {
		return
	}
	w.UpdateDocs(dirs)
	l.actors.SetDocsWatcherInputs(bgactors.DocsWatcherInputs{
		Known: true, DataVersion: dataVersion, ItemEventSeq: itemEventSeq,
	})
}

func (l *Loop) quotaUpdatedAfter(ctx context.Context, after int64) bool {
	if l.cfg.Store == "" {
		return false
	}
	s, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return false
	}
	defer s.Close()
	var count int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND seq>?`, quotaUpdatedKind, after).Scan(&count)
	}); err != nil {
		return false
	}
	return count > 0
}

// recordSyncRefused reports a refused document sync and records it as a drain.sync-refused
// event, which the drain-sync-refused watch rule reads. A refusal identical to the newest
// recorded one (same trunk commit, same detail) adds nothing, so a retry every poll
// interval does not fill the event log.
func (l *Loop) recordSyncRefused(ctx context.Context, tip string, err error) {
	detail := err.Error()
	l.reportf("loop: document sync refused at %.12s; running on the queue the store holds and retrying: %s\n", tip, detail)
	if l.cfg.Store == "" {
		return
	}
	s, openErr := store.OpenRead(ctx, l.cfg.Store)
	if openErr == nil {
		var lastTip, lastDetail string
		_ = s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT coalesce(object_id,''),coalesce(json_extract(payload,'$.detail'),'') FROM events WHERE kind=? ORDER BY seq DESC LIMIT 1`, alarms.SyncRefusedKind).Scan(&lastTip, &lastDetail)
		})
		s.Close()
		if lastTip == tip && lastDetail == detail {
			return
		}
	}
	l.recordSettingsEvent(ctx, alarms.SyncRefusedKind, tip, map[string]any{"detail": detail})
}

// syncPostLanding synchronously updates item-design-<slug> and companion-plan items
// before the next planner pass when a trunk landing touches a design document, a
// companion plan, or a configured roadmap.
func (l *Loop) syncPostLanding(ctx context.Context, candidate Candidate, trunkAfter string, result *LoopResult) {
	if l.nonLanding || candidate.BaseRef != "" || l.cfg.Root == "" || l.cfg.Store == "" {
		return
	}
	changedPaths := l.landedChangedPaths(ctx, candidate, trunkAfter)
	if len(changedPaths) == 0 {
		return
	}
	roadmaps := map[string]bool{
		"docs/roadmap.md":       true,
		"docs/tillr/roadmap.md": true,
	}
	if ps, ok := l.cfg.Steps.(*ProcessSteps); ok {
		for _, r := range ps.syncRoadmaps() {
			roadmaps[filepath.ToSlash(filepath.Clean(r))] = true
		}
	}
	var itemSeat string
	knownDocs := map[string]bool{}
	_ = l.readStore(ctx, func(r *store.Reader) error {
		_ = r.QueryRow(`SELECT COALESCE(seat, '') FROM items WHERE item_id = ?`, candidate.ItemID).Scan(&itemSeat)
		rows, err := r.Query(`SELECT DISTINCT design_doc FROM items WHERE design_doc != ''`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var doc string
			if err := rows.Scan(&doc); err != nil {
				return err
			}
			docPath, _, _ := strings.Cut(doc, "#")
			docPath = filepath.ToSlash(filepath.Clean(docPath))
			if docPath != "" && docPath != "." {
				knownDocs[docPath] = true
			}
		}
		return rows.Err()
	})
	var relevant bool
	var designDocs []string
	for _, p := range changedPaths {
		clean := filepath.ToSlash(filepath.Clean(p))
		if !strings.HasSuffix(clean, ".md") {
			continue
		}
		isDesign := strings.HasPrefix(clean, "docs/design/") && !strings.HasSuffix(clean, "-plan.md") && !roadmaps[clean]
		if isDesign || strings.HasSuffix(clean, "-plan.md") || roadmaps[clean] || knownDocs[clean] {
			relevant = true
		}
		if isDesign {
			designDocs = append(designDocs, clean)
		}
	}
	if !relevant {
		return
	}

	l.actors.SyncMu.Lock()
	defer l.actors.SyncMu.Unlock()

	l.mu.Lock()
	l.syncedSHA = ""
	l.mu.Unlock()

	if ((itemSeat == "design" && !isDesignItemWithSource(candidate.Kind, candidate.IntakeSource, candidate.ItemID)) || item.IsCommentItem(candidate.ItemID)) && len(designDocs) > 0 {
		s, err := store.Open(ctx, l.cfg.Store, true)
		if err != nil {
			l.reportf("loop: post-landing design sync open store: %v\n", err)
		} else {
			for _, docPath := range designDocs {
				// Read the document, companion plan and design index before the write
				// transaction opens, so the write lock never waits on the filesystem or the index command.
				in, skip, err := item.PreloadDesignLanding(ctx, l.cfg.Root, docPath, candidate.ItemID, l.cfg.QuestionsCmd)
				if err != nil {
					l.reportf("loop: post-landing design sync for %s (%s): %v\n", candidate.ItemID, docPath, err)
					continue
				}
				if skip {
					continue
				}
				in.At = l.cfg.Now().UTC()
				if err := s.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := item.SyncDesignLanding(ctx, tx, in)
					return err
				}); err != nil {
					l.reportf("loop: post-landing design sync for %s (%s): %v\n", candidate.ItemID, docPath, err)
				}
			}
			_ = s.Close()
		}
	}

	if _, err := l.refreshDocuments(ctx, result); err != nil {
		l.reportf("loop: post-landing document sync: %v\n", err)
	} else {
		_, _ = l.refreshSyncPlannerCaches(ctx)
	}
	l.actors.DocsGen.Add(1)
	l.signalPassWake()
}

func (l *Loop) landedChangedPaths(ctx context.Context, candidate Candidate, trunkAfter string) []string {
	var out string
	var err error
	if trunkAfter != "" {
		out, err = l.git(ctx, l.cfg.Root, "diff-tree", "--no-commit-id", "--name-only", "-r", "--root", trunkAfter)
	} else if candidate.Worktree != "" && candidate.BaseSHA != "" && candidate.HeadSHA != "" {
		out, err = l.git(ctx, candidate.Worktree, "diff", "--name-only", candidate.BaseSHA, candidate.HeadSHA)
	}
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	return paths
}

func readConflictsCached(r *store.Reader) (map[string]item.Conflict, error) {
	return conflictcache.Read(r)
}

func (*Loop) readConflictsCached(r *store.Reader) (map[string]item.Conflict, error) {
	return readConflictsCached(r)
}
