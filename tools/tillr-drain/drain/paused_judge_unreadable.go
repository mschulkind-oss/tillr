package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

type pausedJudgeHoldInfo struct {
	runID       string
	laneID      string
	backend     string
	seat        string
	workflow    string
	node        string
	baseSHA     string
	headSHA     string
	writerRunID string
	itemState   string
}

func isMissingSchemaErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "no such table") || strings.Contains(msg, "no such column")
}

func pausedRunNonQuota(r *store.Reader, runID string) (*run.Record, bool, error) {
	if runID == "" {
		return nil, false, nil
	}
	rec, err := terminalRecord(r, runID)
	if isMissingSchemaErr(err) {
		return nil, false, nil
	}
	if err != nil || rec == nil {
		return nil, false, err
	}
	if rec.State != run.StatePaused || (rec.EndCause != run.EndRestart && rec.EndCause != "") {
		return nil, false, nil
	}
	if judgeQuotaRefusal(*rec) {
		return nil, false, nil
	}
	backend, err := quotaPauseBackend(r, runID)
	if isMissingSchemaErr(err) {
		backend, err = "", nil
	}
	if err != nil || backend != "" {
		return nil, false, err
	}
	return rec, true, nil
}

func reopenPausedJudgeUnreadable(r *store.Reader, s *pendingHistoryState) error {
	_, _, err := reopenPausedJudgeUnreadableSnapshot(r, s, true)
	return err
}

func reopenPausedJudgeUnreadableForItems(r *store.Reader, s *pendingHistoryState, itemIDs []string) error {
	if len(itemIDs) == 0 {
		return nil
	}
	_, _, err := reopenPausedJudgeUnreadableSnapshotForItems(r, s, true, itemIDs)
	return err
}

// Before paused mid-node runs were retained on pause, a paused verify or judge
// run with no eval.output was settled as a judge-unreadable refusal and marked
// examined. While that paused run is still the item's latest run and held only
// as judge-unreadable (excluding quota pauses), reopen its pending work so the
// planner and loop resume it as paused work once a lane is available.
func reopenPausedJudgeUnreadableSnapshot(r *store.Reader, s *pendingHistoryState, alreadyCloned bool) (*pendingHistoryState, []string, error) {
	return reopenPausedJudgeUnreadableSnapshotForItems(r, s, alreadyCloned, nil)
}

// pausedJudgeReopenFullScans counts how many times reopenPausedJudgeUnreadableSnapshotForItems
// ran its SQLite scan of runs/items/events rather than serving from cache.
var pausedJudgeReopenFullScans atomic.Int64

type pausedJudgeEligibleReadOnceKey struct{}

type pausedJudgeFileStat struct {
	exists  bool
	size    int64
	modNano int64
}

type pausedJudgeFileStamp struct {
	db  pausedJudgeFileStat
	wal pausedJudgeFileStat
}

func statPausedJudgeFile(path string) pausedJudgeFileStat {
	info, err := os.Stat(path)
	if err != nil {
		return pausedJudgeFileStat{}
	}
	return pausedJudgeFileStat{
		exists:  true,
		size:    info.Size(),
		modNano: info.ModTime().UnixNano(),
	}
}

func statPausedJudgeStoreFiles(path string) pausedJudgeFileStamp {
	return pausedJudgeFileStamp{
		db:  statPausedJudgeFile(path),
		wal: statPausedJudgeFile(path + "-wal"),
	}
}

type pausedJudgeEligibleSnapshot struct {
	eligible    map[string]pausedJudgeHoldInfo
	eligibleIDs []string
}

type pausedJudgeEligibleCacheEntry struct {
	mu          sync.Mutex
	dataVersion int64
	eventHead   int64
	anchorSeq   int64
	anchorTS    int64
	anchorKind  string
	fileStamp   pausedJudgeFileStamp
	maxRunRowID int64
	hasRunRowID bool
	snap        pausedJudgeEligibleSnapshot
	hasSnapshot bool
}

var pausedJudgeEligibleCaches sync.Map // cleaned absolute store path -> *pausedJudgeEligibleCacheEntry

func pausedJudgeEligibleCacheFor(path string) *pausedJudgeEligibleCacheEntry {
	if v, ok := pausedJudgeEligibleCaches.Load(path); ok {
		return v.(*pausedJudgeEligibleCacheEntry)
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	clean := filepath.Clean(path)
	if v, ok := pausedJudgeEligibleCaches.Load(clean); ok {
		return v.(*pausedJudgeEligibleCacheEntry)
	}
	entry, _ := pausedJudgeEligibleCaches.LoadOrStore(clean, &pausedJudgeEligibleCacheEntry{})
	return entry.(*pausedJudgeEligibleCacheEntry)
}

func readPausedJudgeMaxRunRowID(r *store.Reader) (int64, bool) {
	var maxID int64
	err := r.QueryRow(`SELECT COALESCE(MAX(rowid), 0) FROM runs`).Scan(&maxID)
	if err != nil {
		return 0, false
	}
	return maxID, true
}

func readPausedJudgeEventAnchor(r *store.Reader, seq int64) (int64, string, bool) {
	if seq <= 0 {
		return 0, "", true
	}
	var ts int64
	var kind string
	err := r.QueryRow(`SELECT ts, kind FROM events WHERE seq = ?`, seq).Scan(&ts, &kind)
	if err != nil {
		return 0, "", false
	}
	return ts, kind, true
}

func samePausedJudgeEventAnchor(r *store.Reader, seq, ts int64, kind string) bool {
	if seq <= 0 {
		return true
	}
	gotTS, gotKind, ok := readPausedJudgeEventAnchor(r, seq)
	return ok && gotTS == ts && gotKind == kind
}

func onlyTelemetryEventsSince(r *store.Reader, sinceSeq int64) (bool, error) {
	var ok bool
	err := r.QueryRow(
		`SELECT NOT EXISTS(
			SELECT 1 FROM events
			WHERE seq > ? AND kind NOT IN (
				'drain.loop-pass',
				'drain.process-cpu',
				'drain.run-scratch-process',
				'run.heartbeat',
				'run.child-session'
			)
		)`,
		sinceSeq,
	).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	return ok, err
}

func tryPausedJudgeEligibleCacheHit(r *store.Reader, storePath string, entry *pausedJudgeEligibleCacheEntry) (pausedJudgeEligibleSnapshot, bool, int64, int64, pausedJudgeFileStamp, bool) {
	dataVersion, dvErr := r.DataVersion()
	eventHead, ehErr := r.EventHeadSeq()
	fileStamp := statPausedJudgeStoreFiles(storePath)
	metaOK := dvErr == nil && ehErr == nil

	entry.mu.Lock()
	hasSnapshot := entry.hasSnapshot
	cachedSnap := entry.snap
	cachedDV := entry.dataVersion
	cachedHead := entry.eventHead
	cachedAnchorSeq := entry.anchorSeq
	cachedAnchorTS := entry.anchorTS
	cachedAnchorKind := entry.anchorKind
	cachedStamp := entry.fileStamp
	cachedMaxRunRowID := entry.maxRunRowID
	cachedHasRunRowID := entry.hasRunRowID
	entry.mu.Unlock()

	if !hasSnapshot || !metaOK {
		return pausedJudgeEligibleSnapshot{}, false, dataVersion, eventHead, fileStamp, metaOK
	}
	// Fast path 1: store did not move at all.
	if dataVersion == cachedDV && eventHead == cachedHead && fileStamp == cachedStamp {
		return cachedSnap, true, dataVersion, eventHead, fileStamp, metaOK
	}
	// Fast path 2: only telemetry events were appended (runs/items/refusals/faults/quota_pauses untouched).
	if eventHead > cachedHead && cachedHasRunRowID && samePausedJudgeEventAnchor(r, cachedAnchorSeq, cachedAnchorTS, cachedAnchorKind) {
		if maxRunRowID, ok := readPausedJudgeMaxRunRowID(r); ok && maxRunRowID == cachedMaxRunRowID {
			if onlyTelem, err := onlyTelemetryEventsSince(r, cachedHead); err == nil && onlyTelem {
				anchorTS, anchorKind, anchorOK := readPausedJudgeEventAnchor(r, eventHead)
				entry.mu.Lock()
				if entry.hasSnapshot && eventHead >= entry.eventHead {
					entry.dataVersion = dataVersion
					entry.eventHead = eventHead
					entry.fileStamp = fileStamp
					if anchorOK {
						entry.anchorSeq = eventHead
						entry.anchorTS = anchorTS
						entry.anchorKind = anchorKind
					}
				}
				entry.mu.Unlock()
				return cachedSnap, true, dataVersion, eventHead, fileStamp, metaOK
			}
		}
	}
	return pausedJudgeEligibleSnapshot{}, false, dataVersion, eventHead, fileStamp, metaOK
}

func loadPausedJudgeEligibleCached(r *store.Reader, scopeItemIDs []string) (pausedJudgeEligibleSnapshot, error) {
	if !runhistory.IsReadOnlyReader(r) {
		return loadPausedJudgeEligibleFull(r, scopeItemIDs)
	}
	if scopeItemIDs != nil {
		// If a warm full snapshot is already valid for this store, filter it with zero scans.
		storePath := r.StorePath()
		if storePath == "" {
			storePath, _ = runhistory.ReaderStorePath(r)
		}
		if storePath != "" {
			entry := pausedJudgeEligibleCacheFor(storePath)
			if snap, hit, _, _, _, _ := tryPausedJudgeEligibleCacheHit(r, storePath, entry); hit {
				return filterPausedJudgeEligible(snap, scopeItemIDs), nil
			}
		}
		return loadPausedJudgeEligibleFull(r, scopeItemIDs)
	}
	v, err := r.ReadOnce(pausedJudgeEligibleReadOnceKey{}, func() (any, error) {
		storePath := r.StorePath()
		if storePath == "" {
			var pathErr error
			storePath, pathErr = runhistory.ReaderStorePath(r)
			if pathErr != nil || storePath == "" {
				return loadPausedJudgeEligibleFull(r, nil)
			}
		}
		entry := pausedJudgeEligibleCacheFor(storePath)
		snap, hit, dataVersion, eventHead, fileStamp, metaOK := tryPausedJudgeEligibleCacheHit(r, storePath, entry)
		if hit {
			return snap, nil
		}
		snap, err := loadPausedJudgeEligibleFull(r, nil)
		if err != nil {
			return pausedJudgeEligibleSnapshot{}, err
		}
		if metaOK {
			maxRunRowID, hasRunRowID := readPausedJudgeMaxRunRowID(r)
			anchorTS, anchorKind, anchorOK := readPausedJudgeEventAnchor(r, eventHead)
			entry.mu.Lock()
			entry.snap = snap
			entry.hasSnapshot = true
			entry.dataVersion = dataVersion
			entry.eventHead = eventHead
			entry.fileStamp = fileStamp
			entry.maxRunRowID = maxRunRowID
			entry.hasRunRowID = hasRunRowID
			if anchorOK {
				entry.anchorSeq = eventHead
				entry.anchorTS = anchorTS
				entry.anchorKind = anchorKind
			} else {
				entry.anchorSeq = 0
				entry.anchorTS = 0
				entry.anchorKind = ""
			}
			entry.mu.Unlock()
		}
		return snap, nil
	})
	if err != nil {
		return pausedJudgeEligibleSnapshot{}, err
	}
	return v.(pausedJudgeEligibleSnapshot), nil
}

func filterPausedJudgeEligible(snap pausedJudgeEligibleSnapshot, scopeItemIDs []string) pausedJudgeEligibleSnapshot {
	if len(snap.eligible) == 0 || len(scopeItemIDs) == 0 {
		return pausedJudgeEligibleSnapshot{}
	}
	scope := make(map[string]bool, len(scopeItemIDs))
	for _, id := range scopeItemIDs {
		scope[id] = true
	}
	out := pausedJudgeEligibleSnapshot{
		eligible: make(map[string]pausedJudgeHoldInfo),
	}
	for _, id := range snap.eligibleIDs {
		if scope[id] {
			out.eligible[id] = snap.eligible[id]
			out.eligibleIDs = append(out.eligibleIDs, id)
		}
	}
	return out
}

func loadPausedJudgeEligibleFull(r *store.Reader, scopeItemIDs []string) (pausedJudgeEligibleSnapshot, error) {
	pausedJudgeReopenFullScans.Add(1)
	var candidateItems []string
	if scopeItemIDs == nil {
		rows, err := r.Query(`SELECT DISTINCT item_id FROM runs WHERE state = ? AND item_id IS NOT NULL AND item_id != ''`, run.StatePaused)
		if err != nil {
			if !isMissingSchemaErr(err) {
				return pausedJudgeEligibleSnapshot{}, err
			}
		} else {
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return pausedJudgeEligibleSnapshot{}, err
				}
				candidateItems = append(candidateItems, id)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return pausedJudgeEligibleSnapshot{}, err
			}
			rows.Close()
		}
	} else {
		seen := map[string]bool{}
		const chunk = 400
		for start := 0; start < len(scopeItemIDs); start += chunk {
			end := start + chunk
			if end > len(scopeItemIDs) {
				end = len(scopeItemIDs)
			}
			batch := scopeItemIDs[start:end]
			args := make([]any, 0, 1+len(batch))
			args = append(args, run.StatePaused)
			for _, id := range batch {
				args = append(args, id)
			}
			placeholders := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			rows, err := r.Query(`SELECT DISTINCT item_id FROM runs WHERE state = ? AND item_id IN (`+placeholders+`)`, args...)
			if err != nil {
				if isMissingSchemaErr(err) {
					break
				}
				return pausedJudgeEligibleSnapshot{}, err
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return pausedJudgeEligibleSnapshot{}, err
				}
				if !seen[id] {
					seen[id] = true
					candidateItems = append(candidateItems, id)
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return pausedJudgeEligibleSnapshot{}, err
			}
			rows.Close()
		}
	}
	if len(candidateItems) == 0 {
		return pausedJudgeEligibleSnapshot{}, nil
	}

	sort.Strings(candidateItems)
	var preMatched []pausedJudgeHoldInfo
	var preMatchedIDs []string
	for _, id := range candidateItems {
		info, ok, err := precheckPausedJudgeUnreadableItem(r, id, nil)
		if err != nil {
			return pausedJudgeEligibleSnapshot{}, err
		}
		if ok {
			preMatched = append(preMatched, info)
			preMatchedIDs = append(preMatchedIDs, id)
		}
	}
	if len(preMatched) == 0 {
		return pausedJudgeEligibleSnapshot{}, nil
	}

	defRec, err := definition.ForReader(r)
	if err != nil {
		if isMissingSchemaErr(err) {
			return pausedJudgeEligibleSnapshot{}, nil
		}
		return pausedJudgeEligibleSnapshot{}, err
	}
	def := defRec.Parsed

	if !holdEnabled(def, ReasonJudgeUnreadable) {
		return pausedJudgeEligibleSnapshot{}, nil
	}

	var eligible map[string]pausedJudgeHoldInfo
	var eligibleIDs []string
	var itemFaults map[string]ItemFault
	var obsHolds map[string]obstacles.Hold
	faultsLoaded := false
	for idx, id := range preMatchedIDs {
		info := preMatched[idx]
		if finishedState(def, info.itemState) || info.itemState != def.Ready {
			continue
		}
		if !faultsLoaded {
			itemFaults, err = ReadItemFaults(r)
			if err != nil {
				return pausedJudgeEligibleSnapshot{}, err
			}
			obsHolds, _, err = ReadObstacleHolds(r)
			if err != nil {
				return pausedJudgeEligibleSnapshot{}, err
			}
			faultsLoaded = true
		}
		if fault, ok := itemFaults[id]; ok && holdEnabled(def, fault.Reason) {
			continue
		}
		if obsHold, ok := obsHolds[id]; ok && holdEnabled(def, obsHold.ReasonCode()) {
			continue
		}
		if eligible == nil {
			eligible = make(map[string]pausedJudgeHoldInfo)
		}
		eligible[id] = info
		eligibleIDs = append(eligibleIDs, id)
	}
	return pausedJudgeEligibleSnapshot{
		eligible:    eligible,
		eligibleIDs: eligibleIDs,
	}, nil
}

func reopenPausedJudgeUnreadableSnapshotForItems(r *store.Reader, s *pendingHistoryState, alreadyCloned bool, scopeItemIDs []string) (*pendingHistoryState, []string, error) {
	if r == nil || s == nil {
		return s, nil, nil
	}

	snap, err := loadPausedJudgeEligibleCached(r, scopeItemIDs)
	if err != nil {
		return s, nil, err
	}

	hadReopened := false
	for _, w := range s.Works {
		if w != nil && w.ReopenedPausedJudge {
			hadReopened = true
			break
		}
	}
	if len(snap.eligible) == 0 && !hadReopened {
		return s, nil, nil
	}

	eligible := snap.eligible
	eligibleIDs := snap.eligibleIDs

	ensureCloned := func() {
		if !alreadyCloned {
			s = shallowClonePendingWorksMaps(s)
			alreadyCloned = true
		}
	}

	var changed []string
	changedSet := map[string]bool{}
	markChanged := func(id string) {
		if !changedSet[id] {
			changedSet[id] = true
			changed = append(changed, id)
		}
	}

	// Revert any previously reopened work whose run is no longer a paused
	// judge-unreadable hold, unless an examination currently holds it in flight.
	for id, w := range s.Works {
		if w == nil || !w.ReopenedPausedJudge {
			continue
		}
		if _, ok := eligible[id]; ok {
			continue
		}
		if !w.Examining && (w.Candidate == nil || w.Candidate.Judge == nil || len(w.Candidate.Judge.Raw) == 0) {
			ensureCloned()
			cur := s.Works[id]
			cp := *cur
			cp.Done = true
			cp.ReopenedPausedJudge = false
			cp.LaneBusyByOther = false
			replacePendingWorkPtr(s, id, cur, &cp)
			markChanged(id)
		}
	}

	var def definition.Definition
	defLoaded := false
	for _, id := range eligibleIDs {
		info := eligible[id]
		w := s.Works[id]
		if w != nil {
			if !w.Done && !w.ReopenedPausedJudge {
				continue
			}
			if !workMatchesPausedJudge(w, info) {
				continue
			}
			if !w.ReopenedPausedJudge || w.Done || w.ReopenedHeadSHA != info.headSHA || w.ReopenedBaseSHA != info.baseSHA || w.ReopenedWriterRunID != info.writerRunID {
				ensureCloned()
				cur := s.Works[id]
				var cp pendingWork
				if cur.Decision.Workflow != nil {
					cp = *internalplanner.CloneWorkValue(reflect.ValueOf(cur)).Interface().(*pendingWork)
				} else {
					cp = *cur
				}
				cp.Done = false
				cp.ReopenedPausedJudge = true
				cp.ReopenedHeadSHA = info.headSHA
				cp.ReopenedBaseSHA = info.baseSHA
				cp.ReopenedWriterRunID = info.writerRunID
				if !cp.Examining {
					cp.Examiner = nil
					cp.ExaminationStartedAt = time.Time{}
				}
				if err := hydrateDecision(r, &cp.Decision); err != nil {
					return s, nil, err
				}
				replacePendingWorkPtr(s, id, cur, &cp)
				markChanged(id)
			}
			continue
		}
		if !defLoaded {
			defRec, err := definition.ForReader(r)
			if err != nil {
				if isMissingSchemaErr(err) {
					return s, changed, nil
				}
				return s, nil, err
			}
			def = defRec.Parsed
			defLoaded = true
		}
		synth, err := synthesizePausedJudgeWork(r, def, id, info)
		if err != nil {
			return s, nil, err
		}
		ensureCloned()
		s.Works[id] = synth
		s.ByRun[info.runID] = synth
		markChanged(id)
	}

	var reopenedIDs []string
	for id, w := range s.Works {
		if w != nil && !w.Done && w.ReopenedPausedJudge {
			reopenedIDs = append(reopenedIDs, id)
		}
	}
	if len(reopenedIDs) == 0 {
		return s, changed, nil
	}

	busyLanes := map[string]string{}
	for id, w := range s.Works {
		if w == nil || w.Done || w.LaneReleased || w.ReopenedPausedJudge || w.Decision.LaneID == "" {
			continue
		}
		busyLanes[w.Decision.LaneID] = id
	}
	sort.Strings(reopenedIDs)
	for _, id := range reopenedIDs {
		w := s.Works[id]
		lane := w.Decision.LaneID
		busy := false
		if lane != "" {
			if holder := busyLanes[lane]; holder != "" && holder != id {
				busy = true
			} else {
				busyLanes[lane] = id
			}
		}
		if w.LaneBusyByOther != busy {
			ensureCloned()
			cur := s.Works[id]
			cp := *cur
			cp.LaneBusyByOther = busy
			replacePendingWorkPtr(s, id, cur, &cp)
			markChanged(id)
		}
	}
	return s, changed, nil
}

func replacePendingWorkPtr(s *pendingHistoryState, itemID string, oldWork, newWork *pendingWork) {
	s.Works[itemID] = newWork
	for runID, cur := range s.ByRun {
		if cur == oldWork {
			s.ByRun[runID] = newWork
		}
	}
}

func workMatchesPausedJudge(w *pendingWork, info pausedJudgeHoldInfo) bool {
	if w.Decision.RunRequest != nil && w.Decision.RunRequest.RunID == info.runID {
		return true
	}
	if w.Candidate != nil {
		if judgeRunID(w.Candidate.RunID) == info.runID {
			return true
		}
		if w.Candidate.Judge != nil && w.Candidate.Judge.Request.RunID == info.runID {
			return true
		}
		if info.writerRunID != "" && w.Candidate.RunID == info.writerRunID {
			return true
		}
	}
	return false
}

func precheckPausedJudgeUnreadableItem(r *store.Reader, itemID string, work *pendingWork) (pausedJudgeHoldInfo, bool, error) {
	if work != nil && !work.Done && !work.ReopenedPausedJudge {
		return pausedJudgeHoldInfo{}, false, nil
	}
	var state string
	err := r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) || isMissingSchemaErr(err) {
		return pausedJudgeHoldInfo{}, false, nil
	}
	if err != nil {
		return pausedJudgeHoldInfo{}, false, err
	}

	latest, ok, err := latestItemRunForPausedCheck(r, itemID)
	if err != nil || !ok || latest.state != run.StatePaused {
		return pausedJudgeHoldInfo{}, false, err
	}
	if _, nonQuota, err := pausedRunNonQuota(r, latest.runID); err != nil || !nonQuota {
		return pausedJudgeHoldInfo{}, false, err
	}

	var refusalSeq int64
	var rawPayload []byte
	err = r.QueryRow(
		`SELECT seq, payload FROM events WHERE kind = ? AND object_type = 'run' AND object_id = ? ORDER BY seq DESC LIMIT 1`,
		RefusalKind, latest.runID,
	).Scan(&refusalSeq, &rawPayload)
	if errors.Is(err, sql.ErrNoRows) || isMissingSchemaErr(err) {
		return pausedJudgeHoldInfo{}, false, nil
	}
	if err != nil {
		return pausedJudgeHoldInfo{}, false, err
	}
	var payload struct {
		Step        string `json:"step"`
		BaseSHA     string `json:"base_sha"`
		HeadSHA     string `json:"head_sha"`
		WriterRunID string `json:"writer_run_id"`
	}
	if err := json.Unmarshal(rawPayload, &payload); err != nil || payload.Step != ReasonJudgeUnreadable {
		return pausedJudgeHoldInfo{}, false, nil
	}

	// Ignore if a later gate verdict, landing, item verdict, or operator retry superseded this hold.
	checkIDs := []string{latest.runID}
	if payload.WriterRunID != "" && payload.WriterRunID != latest.runID {
		checkIDs = append(checkIDs, payload.WriterRunID)
	}
	for _, id := range checkIDs {
		var later bool
		if err := r.QueryRow(
			`SELECT EXISTS(SELECT 1 FROM events WHERE seq > ? AND object_id = ? AND kind IN (?, ?, ?, ?))`,
			refusalSeq, id, GateVerdictKind, LegacyGateVerdictKind, "land.landing", item.VerdictRecordKind,
		).Scan(&later); err != nil {
			return pausedJudgeHoldInfo{}, false, err
		}
		if later {
			return pausedJudgeHoldInfo{}, false, nil
		}
		var retried bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM retries WHERE item_id = ? AND supersedes_run_id = ?)`, itemID, id).Scan(&retried); err != nil && !isMissingSchemaErr(err) {
			return pausedJudgeHoldInfo{}, false, err
		}
		if retried {
			return pausedJudgeHoldInfo{}, false, nil
		}
	}

	return pausedJudgeHoldInfo{
		runID:       latest.runID,
		laneID:      latest.laneID,
		backend:     latest.backend,
		seat:        latest.seat,
		workflow:    latest.workflow,
		node:        latest.node,
		baseSHA:     payload.BaseSHA,
		headSHA:     payload.HeadSHA,
		writerRunID: payload.WriterRunID,
		itemState:   state,
	}, true, nil
}

type itemRunOrderRow struct {
	runID     string
	laneID    string
	backend   string
	seat      string
	workflow  string
	node      string
	state     string
	startedAt int64
	seq       int64
	rowID     int64
}

func latestItemRunForPausedCheck(r *store.Reader, itemID string) (itemRunOrderRow, bool, error) {
	rows, err := r.Query(
		`SELECT run_id, COALESCE(lane_id,''), COALESCE(backend,''), COALESCE(seat,''), COALESCE(workflow,''), COALESCE(node,''), state, started_at, event_seq, rowid
		   FROM runs WHERE item_id = ?`,
		itemID,
	)
	var all []itemRunOrderRow
	if err != nil {
		if !isMissingSchemaErr(err) {
			return itemRunOrderRow{}, false, err
		}
		rows, err = r.Query(
			`SELECT run_id, COALESCE(lane_id,''), COALESCE(backend,''), state, started_at, event_seq, rowid
			   FROM runs WHERE item_id = ?`,
			itemID,
		)
		if err != nil {
			if isMissingSchemaErr(err) {
				return itemRunOrderRow{}, false, nil
			}
			return itemRunOrderRow{}, false, err
		}
		for rows.Next() {
			var row itemRunOrderRow
			if err := rows.Scan(&row.runID, &row.laneID, &row.backend, &row.state, &row.startedAt, &row.seq, &row.rowID); err != nil {
				rows.Close()
				return itemRunOrderRow{}, false, err
			}
			all = append(all, row)
		}
	} else {
		for rows.Next() {
			var row itemRunOrderRow
			if err := rows.Scan(&row.runID, &row.laneID, &row.backend, &row.seat, &row.workflow, &row.node, &row.state, &row.startedAt, &row.seq, &row.rowID); err != nil {
				rows.Close()
				return itemRunOrderRow{}, false, err
			}
			all = append(all, row)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return itemRunOrderRow{}, false, err
	}
	rows.Close()
	if len(all) == 0 {
		return itemRunOrderRow{}, false, nil
	}

	presentIDs := make(map[string]bool, len(all))
	for _, row := range all {
		presentIDs[row.runID] = true
	}
	filtered := all[:0]
	for _, row := range all {
		// A standalone judge run follows its own writer run within the same attempt;
		// late usage events on the writer row do not make the writer newer than its judge.
		if !strings.HasSuffix(row.runID, "-judge") && presentIDs[judgeRunID(row.runID)] {
			continue
		}
		filtered = append(filtered, row)
	}
	all = filtered
	if len(all) == 0 {
		return itemRunOrderRow{}, false, nil
	}

	for i := range all {
		var endingSeq sql.NullInt64
		if err := r.QueryRow(
			`SELECT MAX(seq) FROM events WHERE object_id = ? AND kind IN (?, ?, ?, ?, ?)`,
			all[i].runID, run.FinishKind, RefusalKind, GateVerdictKind, LegacyGateVerdictKind, "land.landing",
		).Scan(&endingSeq); err != nil && !isMissingSchemaErr(err) {
			return itemRunOrderRow{}, false, err
		}
		if endingSeq.Valid && endingSeq.Int64 > all[i].seq {
			all[i].seq = endingSeq.Int64
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].seq != all[j].seq {
			return all[i].seq > all[j].seq
		}
		if all[i].startedAt != all[j].startedAt {
			return all[i].startedAt > all[j].startedAt
		}
		return all[i].rowID > all[j].rowID
	})
	return all[0], true, nil
}

func synthesizePausedJudgeWork(r *store.Reader, def definition.Definition, itemID string, info pausedJudgeHoldInfo) (*pendingWork, error) {
	itemSeat := info.seat
	if itemSeat == "" {
		var s sql.NullString
		if err := r.QueryRow(`SELECT seat FROM items WHERE item_id = ?`, itemID).Scan(&s); err == nil && s.String != "" {
			itemSeat = s.String
		}
	}
	parsedAttempt := attemptFromRunID(itemID, info.runID)
	if parsedAttempt <= 0 && info.writerRunID != "" {
		parsedAttempt = attemptFromRunID(itemID, info.writerRunID)
	}
	decisionAttempt := 1
	if parsedAttempt > 0 {
		decisionAttempt = parsedAttempt
	}
	req := run.Request{
		RunID:    info.runID,
		ItemID:   itemID,
		Attempt:  parsedAttempt,
		LaneID:   info.laneID,
		Backend:  info.backend,
		Seat:     itemSeat,
		Workflow: info.workflow,
		Node:     info.node,
		NodeID:   info.node,
	}
	d := Decision{
		ItemID:      itemID,
		LaneID:      info.laneID,
		Seat:        itemSeat,
		Attempt:     decisionAttempt,
		NodeBaseSHA: info.headSHA,
		RunRequest:  &req,
	}
	if _, _, rawGraph, err := item.ReadWorkflowSelection(r, itemID); err == nil && rawGraph != "" && info.node != "" {
		var graph Workflow
		if json.Unmarshal([]byte(rawGraph), &graph) == nil {
			for idx, st := range graph.Stages {
				if st.ID == info.node {
					d.Workflow = &graph
					d.NodeIndex = idx
					if d.Seat == "" {
						d.Seat = st.Seat
						req.Seat = st.Seat
					}
					break
				}
			}
		}
	}
	var cand *Candidate
	if d.Workflow == nil && (strings.HasSuffix(info.runID, "-judge") || (info.writerRunID != "" && info.writerRunID != info.runID)) {
		writerID := info.writerRunID
		if writerID == "" {
			writerID = strings.TrimSuffix(info.runID, "-judge")
		}
		judgeReq := req
		if judgeReq.Seat == "" {
			judgeReq.Seat = "review"
		}
		cand = &Candidate{
			ItemID:  itemID,
			LaneID:  info.laneID,
			RunID:   writerID,
			BaseSHA: info.baseSHA,
			HeadSHA: info.headSHA,
			Judge:   &JudgeReceipt{Request: judgeReq},
		}
		writerReq := run.Request{
			RunID:   writerID,
			ItemID:  itemID,
			Attempt: parsedAttempt,
			LaneID:  info.laneID,
			Backend: info.backend,
			Seat:    itemSeat,
		}
		d.RunRequest = &writerReq
	}
	identifyDecision(&d)
	return &pendingWork{
		Decision:            d,
		BaseSHA:             info.baseSHA,
		Candidate:           cand,
		Ready:               false,
		LaneReleased:        info.laneID == "",
		ReopenedPausedJudge: true,
		ReopenedHeadSHA:     info.headSHA,
		ReopenedBaseSHA:     info.baseSHA,
		ReopenedWriterRunID: info.writerRunID,
	}, nil
}

func (l *Loop) restoreReopenedPausedLane(ctx context.Context, work *pendingWork, d Decision) error {
	if l.nonLanding || work == nil || !work.ReopenedPausedJudge || d.LaneID == "" {
		return nil
	}
	laneDir := l.laneDirPath(d.LaneID)
	worktree := l.lanePath(d.LaneID)
	if _, err := os.Stat(worktree); err == nil {
		dirty, err := l.uncommittedPaths(ctx, worktree)
		if err != nil {
			return err
		}
		if len(dirty) > 0 {
			return laneRefusalf(d.LaneID, ReasonLaneUncommittedWork,
				"commit or remove the files, or reset the lane deliberately (tillr-drain README, \"Resetting a lane\")",
				"lane %s has %d uncommitted paths (%s) before restoring paused candidate", d.LaneID, len(dirty), dirty[0])
		}
	}

	stageRunID := ""
	pinRunID := ""
	wantHead := strings.TrimSpace(work.ReopenedHeadSHA)
	wantBase := strings.TrimSpace(work.ReopenedBaseSHA)
	if work.Candidate != nil {
		stageRunID = work.Candidate.RunID
		pinRunID = work.Candidate.RunID
		if work.Candidate.HeadSHA != "" {
			wantHead = work.Candidate.HeadSHA
		}
		if work.Candidate.BaseSHA != "" {
			wantBase = work.Candidate.BaseSHA
		}
	} else if d.RunRequest != nil {
		stageRunID = d.RunRequest.RunID
		if work.ReopenedWriterRunID != "" {
			stageRunID = work.ReopenedWriterRunID
		}
		pinRunID = d.RunRequest.RunID
		if wantHead == "" {
			wantHead = strings.TrimSpace(d.NodeBaseSHA)
		}
	}
	if wantBase == "" {
		wantBase = strings.TrimSpace(work.BaseSHA)
	}

	if stageRunID != "" {
		runDir := RunDir(l.cfg.Root, stageRunID)
		if info, err := os.Stat(runDir); err == nil && info.IsDir() {
			for _, name := range []string{TargetFile, PatchRefFile} {
				src := filepath.Join(runDir, name)
				dst := filepath.Join(laneDir, name)
				if raw, readErr := os.ReadFile(src); readErr == nil {
					if writeErr := os.WriteFile(dst, raw, 0644); writeErr != nil {
						return writeErr
					}
				} else if os.IsNotExist(readErr) {
					if rmErr := os.Remove(dst); rmErr != nil && !os.IsNotExist(rmErr) {
						return rmErr
					}
				} else {
					return readErr
				}
			}
			for _, name := range []string{BriefFile, FenceFile, BaseSHAFile, ItemBaseSHAFile, ItemFenceFile, SessionIDFile, endingCapabilityFile, braceLiteralsFile, "conflict.json"} {
				src := filepath.Join(runDir, name)
				raw, readErr := os.ReadFile(src)
				if os.IsNotExist(readErr) {
					continue
				}
				if readErr != nil {
					return readErr
				}
				if writeErr := os.WriteFile(filepath.Join(laneDir, name), raw, 0644); writeErr != nil {
					return writeErr
				}
			}
		}
	}
	if wantBase != "" && l.laneBase(d.LaneID) == "" {
		if err := os.MkdirAll(laneDir, 0755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(wantBase+"\n"), 0644); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(laneDir, ItemBaseSHAFile)); os.IsNotExist(err) {
			if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(wantBase+"\n"), 0644); err != nil {
				return err
			}
		}
	}

	target := l.laneTarget(d.LaneID)
	if target != worktree {
		if _, err := os.Stat(target); err == nil {
			dirty, err := l.uncommittedPaths(ctx, target)
			if err != nil {
				return err
			}
			if len(dirty) > 0 {
				return laneRefusalf(d.LaneID, ReasonLaneUncommittedWork,
					"commit or remove the files, or reset the lane deliberately (tillr-drain README, \"Resetting a lane\")",
					"lane %s target has %d uncommitted paths (%s) before restoring paused candidate", d.LaneID, len(dirty), dirty[0])
			}
		}
	}

	pinRepo := l.lanePinRepository(d.LaneID)
	if wantHead == "" && pinRunID != "" {
		if pinned, err := l.revParse(ctx, pinRepo, pinRef(pinRunID)+"^{commit}"); err == nil {
			wantHead = strings.TrimSpace(pinned)
		}
	}
	if wantHead == "" {
		return nil
	}

	if _, err := os.Stat(target); os.IsNotExist(err) && target == worktree {
		trunk, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
		if err != nil {
			return err
		}
		stager := &LaneStager{Root: l.cfg.Root, LaneRoot: l.cfg.LaneRoot, Store: l.cfg.Store, Now: l.cfg.Now}
		if err := stager.ensureWorktree(ctx, StageSpec{LaneID: d.LaneID, ItemID: d.ItemID, RunID: stageRunID, BaseSHA: trunk}, laneDir, worktree); err != nil {
			return err
		}
	}

	curHead, err := l.revParse(ctx, target, "HEAD")
	if err == nil && strings.TrimSpace(curHead) == wantHead {
		return nil
	}
	if _, err := l.git(ctx, target, "cat-file", "-e", wantHead+"^{commit}"); err != nil {
		return fmt.Errorf("paused candidate commit %s is missing from %s: %w", wantHead, d.LaneID, err)
	}
	if target == worktree {
		if _, err := l.git(ctx, target, "checkout", "--force", "-B", LaneBranch(l.cfg.LaneRoot, d.LaneID), wantHead); err != nil {
			return fmt.Errorf("restoring paused candidate %s on %s: %w", shortSHA(wantHead), d.LaneID, err)
		}
		return nil
	}
	if _, err := l.git(ctx, target, "checkout", "--force", wantHead); err != nil {
		return fmt.Errorf("restoring paused fork candidate %s on %s: %w", shortSHA(wantHead), d.LaneID, err)
	}
	return nil
}
